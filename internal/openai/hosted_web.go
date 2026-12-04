package openai

import (
	"encoding/json"
	"errors"
	"net/url"
	"slices"

	"github.com/juev/gamma/internal/agent"
)

func readHostedWeb(raw json.RawMessage) (agent.HostedWebActivity, error) {
	var call struct {
		ID, Status string
		Action     struct{ Type, URL string }
	}
	if json.Unmarshal(raw, &call) != nil || call.ID == "" || call.Status != "completed" {
		return agent.HostedWebActivity{}, errors.New("Responses: invalid hosted web activity")
	}
	a := agent.HostedWebActivity{Action: call.Action.Type}
	switch a.Action {
	case "search":
	case "open_page", "find_in_page":
		if sourceURL(call.Action.URL) {
			a.Sources = []string{call.Action.URL}
		}
	default:
		return a, errors.New("Responses: unsupported hosted web action")
	}
	return a, nil
}

func citations(raw json.RawMessage) ([]string, error) {
	var message struct {
		Content []struct {
			Type        string
			Annotations []struct{ Type, URL string }
		}
	}
	if json.Unmarshal(raw, &message) != nil {
		return nil, errors.New("Responses: invalid citation metadata")
	}
	var sources []string
	for _, part := range message.Content {
		if part.Type != "output_text" {
			continue
		}
		for _, annotation := range part.Annotations {
			if annotation.Type == "url_citation" && sourceURL(annotation.URL) && !slices.Contains(sources, annotation.URL) {
				sources = append(sources, annotation.URL)
				if len(sources) == 32 {
					return sources, nil
				}
			}
		}
	}
	return sources, nil
}

func sourceURL(raw string) bool {
	if len(raw) > 2048 {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil
}
