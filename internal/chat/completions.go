package chat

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

// Provider keeps the wire representation of tool exchanges for one turn.
type Provider struct {
	endpoint, model, key string
	textOnly             bool
	client               *http.Client
	messages             []message
	historyOffset, steps int
}

type message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
}

type toolCall struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Function function `json:"function"`
}

type function struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

func New(endpoint, model, key string, textOnly bool) *Provider {
	return &Provider{endpoint: endpoint, model: model, key: key, textOnly: textOnly, client: &http.Client{
		Timeout:       2 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (p *Provider) Stream(ctx context.Context, turn agent.Request, emit func(agent.Event) error) error {
	if p.steps >= 8 {
		return errors.New("Chat Completions: turn exceeded 8 model steps")
	}
	p.steps++
	if p.messages == nil {
		for _, m := range turn.Previous {
			p.messages = append(p.messages, message{Role: m.Role, Content: m.Content})
		}
		p.messages = append(p.messages, message{Role: "user", Content: turn.Prompt})
	}
	for _, event := range turn.History[p.historyOffset:] {
		if event.Result == nil {
			continue
		}
		outcome := event.Result.Output
		if event.Result.Error != "" {
			outcome = "Error: " + event.Result.Error
		}
		p.messages = append(p.messages, message{Role: "tool", ToolCallID: event.Result.ID, Content: outcome})
	}
	p.historyOffset = len(turn.History)

	type definition struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	}
	type tool struct {
		Type     string     `json:"type"`
		Function definition `json:"function"`
	}
	var tools []tool
	if !p.textOnly {
		for _, spec := range turn.Tools {
			tools = append(tools, tool{Type: "function", Function: definition{spec.Name, spec.Description, json.RawMessage(spec.Parameters)}})
		}
	}
	body, err := json.Marshal(struct {
		Model     string    `json:"model"`
		Messages  []message `json:"messages"`
		Stream    bool      `json:"stream"`
		Tools     []tool    `json:"tools,omitempty"`
		MaxTokens int       `json:"max_tokens"`
	}{p.model, p.messages, true, tools, agent.MaxOutputTokens})
	if err != nil {
		return errors.New("Chat Completions: could not encode request")
	}
	if err := turn.CheckContextSize(len(body)); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("Chat Completions: could not build request")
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
		return errors.New("Chat Completions: request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if len(tools) > 0 && (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity) {
			return fmt.Errorf("Chat Completions: HTTP %d with tools requested; set text_only if the model does not support tools", resp.StatusCode)
		}
		return fmt.Errorf("Chat Completions: HTTP %d", resp.StatusCode)
	}
	if media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || media != "text/event-stream" {
		return errors.New("Chat Completions: expected text/event-stream")
	}
	answer, err := readStream(resp.Body, len(tools) > 0, emit)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	p.messages = append(p.messages, answer)
	return nil
}

func readStream(body io.Reader, toolsEnabled bool, emit func(agent.Event) error) (message, error) {
	const maxFrame = 1 << 20
	scanner := bufio.NewScanner(io.LimitReader(body, 8<<20))
	scanner.Buffer(make([]byte, 4096), maxFrame)
	var frame, text strings.Builder
	var calls []toolCall
	var finish string
	for scanner.Scan() {
		line := scanner.Text()
		if field, value, _ := strings.Cut(line, ":"); field == "data" {
			if frame.Len()+len(value)+1 > maxFrame {
				return message{}, errors.New("Chat Completions: stream event too large")
			}
			frame.WriteString(strings.TrimPrefix(value, " "))
			frame.WriteByte('\n')
			continue
		}
		if line != "" || frame.Len() == 0 {
			continue
		}
		if strings.TrimSpace(frame.String()) == "[DONE]" {
			return complete(text.String(), calls, finish, emit)
		}
		var chunk struct {
			Error   json.RawMessage
			Choices []struct {
				Index  int
				Finish string `json:"finish_reason"`
				Delta  struct {
					Content   string
					ToolCalls []struct {
						Index *int
						toolCall
					} `json:"tool_calls"`
					LegacyCall json.RawMessage `json:"function_call"`
				}
			}
		}
		if json.Unmarshal([]byte(frame.String()), &chunk) != nil || chunk.Choices == nil || len(chunk.Choices) > 1 ||
			(len(chunk.Error) > 0 && string(chunk.Error) != "null") {
			return message{}, errors.New("Chat Completions: invalid stream event")
		}
		frame.Reset()
		if len(chunk.Choices) == 0 {
			continue
		}
		choice := chunk.Choices[0]
		if choice.Index != 0 || finish != "" {
			return message{}, errors.New("Chat Completions: unexpected stream choice")
		}
		if len(choice.Delta.LegacyCall) > 0 && string(choice.Delta.LegacyCall) != "null" {
			return message{}, errors.New("Chat Completions: legacy function_call is unsupported")
		}
		for _, d := range choice.Delta.ToolCalls {
			if !toolsEnabled {
				return message{}, errors.New("Chat Completions: model requested tools while they were disabled")
			}
			if d.Index == nil || *d.Index < 0 || *d.Index >= 64 || *d.Index > len(calls) {
				return message{}, errors.New("Chat Completions: invalid tool call index")
			}
			if *d.Index == len(calls) {
				calls = append(calls, toolCall{})
			}
			c := &calls[*d.Index]
			if (d.ID != "" && c.ID != "" && d.ID != c.ID) ||
				(d.Type != "" && d.Type != "function") {
				return message{}, errors.New("Chat Completions: conflicting or unsupported tool call")
			}
			if d.ID != "" {
				c.ID = d.ID
			}
			if d.Type != "" {
				c.Type = d.Type
			}
			c.Function.Name += d.Function.Name
			c.Function.Arguments += d.Function.Arguments
		}
		if delta := choice.Delta.Content; delta != "" {
			text.WriteString(delta)
			if err := emit(agent.Event{Type: "text", Text: delta}); err != nil {
				return message{}, err
			}
		}
		finish = choice.Finish
	}
	if scanner.Err() != nil {
		return message{}, errors.New("Chat Completions: could not read stream")
	}
	return message{}, errors.New("Chat Completions: stream ended before [DONE]")
}

func complete(text string, calls []toolCall, finish string, emit func(agent.Event) error) (message, error) {
	if (finish != "stop" || len(calls) != 0) && (finish != "tool_calls" || len(calls) == 0) {
		return message{}, errors.New("Chat Completions: incomplete response or inconsistent finish reason")
	}
	ready := make([]agent.ToolCall, 0, len(calls))
	ids := make(map[string]bool, len(calls))
	for _, call := range calls {
		c := agent.ToolCall{ID: call.ID, Name: call.Function.Name}
		if call.Type != "function" || c.ID == "" || c.Name == "" || ids[c.ID] ||
			json.Unmarshal([]byte(call.Function.Arguments), &c.Args) != nil || c.Args == nil {
			return message{}, errors.New("Chat Completions: invalid function call")
		}
		ids[c.ID] = true
		ready = append(ready, c)
	}
	for i := range ready {
		if err := emit(agent.Event{Type: "tool_call_start", Call: &ready[i]}); err != nil {
			return message{}, err
		}
	}
	return message{Role: "assistant", Content: text, ToolCalls: calls}, nil
}
