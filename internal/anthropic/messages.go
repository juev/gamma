// Package anthropic adapts the streaming Messages API to Gamma's agent loop.
package anthropic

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

const endpoint = "https://api.anthropic.com/v1/messages"

// Provider is used for one turn.
type Provider struct {
	model, key           string
	client               *http.Client
	messages             []message
	historyOffset, steps int
}

type message struct {
	Role    string  `json:"role"`
	Content []block `json:"content"`
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   *string         `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

func New(model, key string) *Provider {
	return &Provider{model: model, key: key, client: &http.Client{
		Timeout:       2 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (p *Provider) Stream(ctx context.Context, turn agent.Request, emit func(agent.Event) error) error {
	if p.steps >= 8 {
		return errors.New("Messages: turn exceeded 8 model steps")
	}
	p.steps++
	if p.messages == nil {
		for _, m := range turn.Previous {
			if m.Content != "" {
				p.messages = append(p.messages, message{m.Role, []block{{Type: "text", Text: m.Content}}})
			}
		}
		p.messages = append(p.messages, message{"user", []block{{Type: "text", Text: turn.Prompt}}})
	}
	var results []block
	for _, event := range turn.History[p.historyOffset:] {
		if event.Result == nil {
			continue
		}
		outcome := event.Result.Output
		if event.Result.Error != "" {
			outcome = event.Result.Error
		}
		results = append(results, block{Type: "tool_result", ToolUseID: event.Result.ID, Content: &outcome, IsError: event.Result.Error != ""})
	}
	if len(results) > 0 {
		p.messages = append(p.messages, message{"user", results})
	}
	p.historyOffset = len(turn.History)

	type tool struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"input_schema"`
	}
	var tools []tool
	for _, spec := range turn.Tools {
		tools = append(tools, tool{spec.Name, spec.Description, json.RawMessage(spec.Parameters)})
	}
	body, err := json.Marshal(struct {
		Model     string    `json:"model"`
		Messages  []message `json:"messages"`
		Stream    bool      `json:"stream"`
		MaxTokens int       `json:"max_tokens"`
		Tools     []tool    `json:"tools,omitempty"`
	}{p.model, p.messages, true, agent.MaxOutputTokens, tools})
	if err != nil {
		return errors.New("Messages: could not encode request")
	}
	if err := turn.CheckContextSize(len(body)); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("Messages: could not build request")
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	req.Header.Set("X-Api-Key", p.key)
	resp, err := p.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("Messages: request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Messages: HTTP %d", resp.StatusCode)
	}
	if media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || media != "text/event-stream" {
		return errors.New("Messages: expected text/event-stream")
	}
	answer, err := readStream(resp.Body, len(tools) > 0, emit)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	p.messages = append(p.messages, message{"assistant", answer})
	return nil
}

func readStream(body io.Reader, toolsEnabled bool, emit func(agent.Event) error) ([]block, error) {
	const maxFrame = 1 << 20
	scanner := bufio.NewScanner(io.LimitReader(body, 8<<20))
	scanner.Buffer(make([]byte, 4096), maxFrame)
	var frame, delta strings.Builder
	var blocks []block
	var calls []agent.ToolCall
	ids := make(map[string]bool)
	var eventName, reason string
	started, active := false, false
	index := 0
	invalid := errors.New("Messages: invalid stream event sequence")
	for scanner.Scan() {
		line := scanner.Text()
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			eventName = value
		case "data":
			if frame.Len()+len(value)+1 > maxFrame {
				return nil, errors.New("Messages: stream event too large")
			}
			frame.WriteString(value)
			frame.WriteByte('\n')
		case "":
			if line != "" {
				continue
			}
			if frame.Len() == 0 {
				eventName = ""
				continue
			}
			var event struct {
				Type    string
				Index   *int
				Message *message
				Block   block `json:"content_block"`
				Delta   struct {
					Type        string
					Text        *string
					PartialJSON *string `json:"partial_json"`
					StopReason  string  `json:"stop_reason"`
				}
			}
			if json.Unmarshal([]byte(frame.String()), &event) != nil || event.Type == "" || (eventName != "" && eventName != event.Type) {
				return nil, invalid
			}
			frame.Reset()
			eventName = ""
			switch event.Type {
			case "error":
				return nil, errors.New("Messages: stream error")
			case "message_start":
				if started || event.Message == nil || event.Message.Role != "assistant" || len(event.Message.Content) != 0 {
					return nil, invalid
				}
				started = true
			case "content_block_start":
				if !started || active || reason != "" || event.Index == nil || *event.Index != index || index >= 128 {
					return nil, invalid
				}
				b := event.Block
				switch b.Type {
				case "text":
					if b.Text != "" {
						if err := emit(agent.Event{Type: "text", Text: b.Text}); err != nil {
							return nil, err
						}
					}
				case "tool_use":
					if !toolsEnabled || b.ID == "" || b.Name == "" || ids[b.ID] {
						return nil, invalid
					}
					ids[b.ID] = true
				default:
					return nil, errors.New("Messages: unsupported content block")
				}
				blocks = append(blocks, b)
				active = true
			case "content_block_delta":
				if !active || event.Index == nil || *event.Index != index {
					return nil, invalid
				}
				switch blocks[len(blocks)-1].Type {
				case "text":
					if event.Delta.Type != "text_delta" || event.Delta.Text == nil {
						return nil, invalid
					}
					delta.WriteString(*event.Delta.Text)
					if err := emit(agent.Event{Type: "text", Text: *event.Delta.Text}); err != nil {
						return nil, err
					}
				case "tool_use":
					if event.Delta.Type != "input_json_delta" || event.Delta.PartialJSON == nil {
						return nil, invalid
					}
					delta.WriteString(*event.Delta.PartialJSON)
				}
			case "content_block_stop":
				if !active || event.Index == nil || *event.Index != index {
					return nil, invalid
				}
				b := &blocks[len(blocks)-1]
				if b.Type == "text" {
					b.Text += delta.String()
					if b.Text == "" {
						blocks = blocks[:len(blocks)-1]
					}
				} else {
					c := agent.ToolCall{ID: b.ID, Name: b.Name}
					if json.Unmarshal(b.Input, &c.Args) != nil || c.Args == nil {
						return nil, invalid
					}
					if delta.Len() > 0 {
						if len(c.Args) != 0 {
							return nil, invalid
						}
						b.Input = json.RawMessage(delta.String())
						if json.Unmarshal(b.Input, &c.Args) != nil || c.Args == nil {
							return nil, invalid
						}
					}
					calls = append(calls, c)
				}
				delta.Reset()
				index++
				active = false
			case "message_delta":
				if !started || active || (reason != "" && event.Delta.StopReason != "" && event.Delta.StopReason != reason) {
					return nil, invalid
				}
				if event.Delta.StopReason != "" {
					reason = event.Delta.StopReason
				}
			case "message_stop":
				finished := len(calls) == 0 && (reason == "end_turn" || reason == "stop_sequence")
				usesTools := len(calls) > 0 && reason == "tool_use"
				if !started || active || !(finished || usesTools) {
					return nil, errors.New("Messages: incomplete response or inconsistent stop reason")
				}
				for i := range calls {
					if err := emit(agent.Event{Type: "tool_call_start", Call: &calls[i]}); err != nil {
						return nil, err
					}
				}
				return blocks, nil
			}
		}
	}
	if scanner.Err() != nil {
		return nil, errors.New("Messages: could not read stream")
	}
	return nil, errors.New("Messages: stream ended before message_stop")
}
