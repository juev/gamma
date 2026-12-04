// Package openai adapts the Responses API to Gamma's provider contract.
package openai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/juev/gamma/internal/agent"
)

const Endpoint = "https://api.openai.com/v1/responses"

// Provider is used for one turn. API response items stay out of the core.
type Provider struct {
	endpoint, model, key string
	client               *http.Client
	input                []json.RawMessage
	historyOffset, steps int
}

func New(endpoint, model, key string) *Provider {
	return &Provider{endpoint: endpoint, model: model, key: key, client: &http.Client{
		Timeout:       2 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (p *Provider) Stream(ctx context.Context, turn agent.Request, emit func(agent.Event) error) error {
	if p.steps >= 8 {
		return errors.New("Responses: turn exceeded 8 model steps")
	}
	p.steps++
	if p.input == nil {
		messages := make([]agent.Message, 0, len(turn.Previous)+1)
		messages = append(messages, turn.Previous...)
		messages = append(messages, agent.Message{Role: "user", Content: turn.Prompt})
		for _, message := range messages {
			raw, err := json.Marshal(message)
			if err != nil {
				return err
			}
			p.input = append(p.input, raw)
		}
	}
	for _, event := range turn.History[p.historyOffset:] {
		if event.Result == nil {
			continue
		}
		outcome := event.Result.Output
		if event.Result.Error != "" {
			outcome = "Error: " + event.Result.Error
		}
		result, err := json.Marshal(struct {
			Type   string `json:"type"`
			CallID string `json:"call_id"`
			Output string `json:"output"`
		}{"function_call_output", event.Result.ID, outcome})
		if err != nil {
			return err
		}
		p.input = append(p.input, result)
	}
	p.historyOffset = len(turn.History)

	type functionTool struct {
		Type        string          `json:"type"`
		Name        string          `json:"name,omitempty"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
		Strict      bool            `json:"strict,omitempty"`
	}
	var tools []functionTool
	for _, spec := range turn.Tools {
		tools = append(tools, functionTool{
			Type: "function", Name: spec.Name, Description: spec.Description,
			Parameters: json.RawMessage(spec.Parameters), Strict: true,
		})
	}
	hosted := turn.HostedWebSearch && p.endpoint == Endpoint && (p.model == "gpt-6.2-astra" || p.model == "gpt-5.4")
	if hosted {
		tools = append(tools, functionTool{Type: "web_search"})
	}
	body, err := json.Marshal(struct {
		Model           string            `json:"model"`
		Input           []json.RawMessage `json:"input"`
		Stream          bool              `json:"stream"`
		Store           bool              `json:"store"`
		Include         []string          `json:"include"`
		Tools           []functionTool    `json:"tools,omitempty"`
		MaxOutputTokens int               `json:"max_output_tokens"`
	}{
		Model: p.model, Input: p.input, Stream: true, Store: false,
		Include: []string{"reasoning.encrypted_content"}, MaxOutputTokens: agent.MaxOutputTokens,
		Tools: tools,
	})
	if err != nil {
		return errors.New("Responses: could not encode request")
	}
	if err := turn.CheckContextSize(len(body)); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("Responses: could not build request")
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	if p.key != "" {
		req.Header.Set("Authorization", "Bearer "+p.key)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.New("Responses: request timed out")
		}
		return errors.New("Responses: request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Responses: HTTP %d", resp.StatusCode)
	}
	if media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || media != "text/event-stream" {
		return errors.New("Responses: expected text/event-stream")
	}
	output, err := readResponse(resp.Body, hosted, emit)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	p.input = append(p.input, output...)
	return nil
}

func readResponse(body io.Reader, hosted bool, emit func(agent.Event) error) ([]json.RawMessage, error) {
	const maxFrame = 1 << 20
	scanner := bufio.NewScanner(io.LimitReader(body, 8<<20))
	scanner.Buffer(make([]byte, 4096), maxFrame)
	var data strings.Builder
	for scanner.Scan() {
		line := scanner.Text()
		if field, value, ok := strings.Cut(line, ":"); field == "data" {
			if ok {
				value = strings.TrimPrefix(value, " ")
			}
			if data.Len()+len(value)+1 > maxFrame {
				return nil, errors.New("Responses: stream event too large")
			}
			data.WriteString(value)
			data.WriteByte('\n')
			continue
		}
		if line != "" || data.Len() == 0 {
			continue
		}
		var event struct {
			Type     string
			Delta    *string
			Response struct {
				Status string
				Output []json.RawMessage
			}
		}
		if err := json.Unmarshal([]byte(data.String()), &event); err != nil || event.Type == "" {
			return nil, errors.New("Responses: invalid stream event")
		}
		data.Reset()
		switch event.Type {
		case "response.output_text.delta", "response.refusal.delta":
			if event.Delta == nil {
				return nil, errors.New("Responses: invalid text delta")
			}
			if err := emit(agent.Event{Type: "text", Text: *event.Delta}); err != nil {
				return nil, err
			}
		case "response.completed":
			if event.Response.Status != "completed" || event.Response.Output == nil {
				return nil, errors.New("Responses: invalid completed response")
			}
			return event.Response.Output, emitOutput(event.Response.Output, hosted, emit)
		case "response.failed":
			return nil, errors.New("Responses: response failed")
		case "response.incomplete":
			return nil, errors.New("Responses: response incomplete")
		case "error":
			return nil, errors.New("Responses: stream error")
		}
	}
	if scanner.Err() != nil {
		return nil, errors.New("Responses: could not read stream")
	}
	return nil, errors.New("Responses: stream ended before response.completed")
}

func emitOutput(output []json.RawMessage, hosted bool, emit func(agent.Event) error) error {
	var calls []agent.ToolCall
	var activity []agent.HostedWebActivity
	ids := make(map[string]bool)
	for _, raw := range output {
		var item struct {
			Type      string
			Name      string
			Status    string
			CallID    string `json:"call_id"`
			Arguments string
		}
		if json.Unmarshal(raw, &item) != nil {
			return errors.New("Responses: invalid output item")
		}
		switch item.Type {
		case "message":
			if hosted {
				sources, err := citations(raw)
				if err != nil {
					return err
				}
				if len(sources) > 0 {
					activity = append(activity, agent.HostedWebActivity{Action: "citations", Sources: sources})
				}
			}
		case "reasoning":
		case "web_search_call":
			if !hosted {
				return errors.New("Responses: hosted web search is disabled")
			}
			a, err := readHostedWeb(raw)
			if err != nil {
				return err
			}
			activity = append(activity, a)
		case "function_call":
			call := agent.ToolCall{ID: item.CallID, Name: item.Name}
			if (item.Status != "" && item.Status != "completed") ||
				call.ID == "" || ids[call.ID] || call.Name == "" ||
				json.Unmarshal([]byte(item.Arguments), &call.Args) != nil || call.Args == nil {
				return errors.New("Responses: invalid function call")
			}
			ids[call.ID] = true
			calls = append(calls, call)
		default:
			return errors.New("Responses: unsupported output item")
		}
	}
	for i := range activity {
		if err := emit(agent.Event{Type: "hosted_web_search", HostedWeb: &activity[i]}); err != nil {
			return err
		}
	}
	for i := range calls {
		if err := emit(agent.Event{Type: "tool_call_start", Call: &calls[i]}); err != nil {
			return err
		}
	}
	return nil
}
