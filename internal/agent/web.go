package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"
)

const (
	mwmblSearchURL    = "https://api.mwmbl.org/search/"
	deepSeekSearchURL = "https://api.deepseek.com/v1/tools/search"
	deepSeekFetchURL  = "https://api.deepseek.com/v1/tools/fetch"
	maxWebBytes       = 2 << 20
)

// WebOptions selects the DeepSeek web API only when explicitly configured.
// The zero value uses Mwmbl search and direct page fetch without credentials.
type WebOptions struct {
	DeepSeekKey string
	Transport   http.RoundTripper // Optional transport for a controlled runtime.
}

type webBackend struct {
	client    *http.Client
	searchURL string
	fetchURL  string // Empty uses direct GET.
	key       string
}

var publicWebClient = &http.Client{
	Transport: &http.Transport{
		DialContext:            dialPublicWeb,
		TLSHandshakeTimeout:    5 * time.Second,
		IdleConnTimeout:        30 * time.Second,
		MaxIdleConns:           8,
		MaxResponseHeaderBytes: 64 << 10,
	},
	Timeout:       12 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func newWebTools(opts WebOptions) []tool {
	client := publicWebClient
	if opts.Transport != nil {
		configured := *client
		configured.Transport = opts.Transport
		client = &configured
	}
	web := webBackend{client: client, searchURL: mwmblSearchURL}
	if opts.DeepSeekKey != "" {
		web = webBackend{
			client: client, searchURL: deepSeekSearchURL, fetchURL: deepSeekFetchURL, key: opts.DeepSeekKey,
		}
	}
	return web.tools()
}

func (w webBackend) tools() []tool {
	search := readOnlyTool("web_search", "Find public web pages by query. Null limit uses 10 results.",
		searchSchema, w.search)
	search.destination = func(ToolCall) (string, error) { return w.searchURL, nil }
	fetch := readOnlyTool("web_fetch", "Read a public HTTP or HTTPS page by URL.",
		`{"type":"object","properties":{"url":{"type":"string"}},"required":["url"],"additionalProperties":false}`, w.fetch)
	fetch.destination = func(call ToolCall) (string, error) {
		args, err := decodeArgs[fetchQuery](call)
		if err != nil {
			return "", err
		}
		target, err := pageURL(args.URL)
		if err != nil {
			return "", err
		}
		if w.fetchURL != "" {
			return w.fetchURL, nil
		}
		return target.String(), nil
	}
	return []tool{search, fetch}
}

type searchHit struct {
	URL     string `json:"url"`
	Title   string `json:"title"`
	Excerpt string `json:"excerpt"`
}

func (w webBackend) search(ctx context.Context, _ string, args searchQuery) (string, error) {
	query := args.Query
	if strings.TrimSpace(query) == "" || len(query) > 1024 || strings.ContainsAny(query, "\x00\r\n") {
		return "", errors.New("web_search requires a non-empty, single-line query of at most 1024 bytes")
	}
	limit := 10
	if args.Limit != nil {
		limit = *args.Limit
	}
	if limit < 1 || limit > 50 {
		return "", errors.New("web search limit must be between 1 and 50")
	}
	var hits []searchHit
	if w.key == "" {
		var err error
		hits, err = w.mwmbl(ctx, query)
		if err != nil {
			return "", err
		}
	} else {
		if utf8.RuneCountInString(query) > 128 {
			return "", errors.New("DeepSeek query exceeds 128 characters")
		}
		var response struct {
			Results []struct {
				URL, Title, Snippet string
			}
		}
		payload := struct {
			Query string `json:"query"`
			Count int    `json:"count"`
		}{query, limit}
		if err := w.requestJSON(ctx, w.searchURL, payload, &response); err != nil {
			return "", err
		}
		for _, hit := range response.Results {
			hits = append(hits, searchHit{hit.URL, hit.Title, hit.Snippet})
		}
	}
	var out cappedOutput
	for _, hit := range hits {
		if _, err := pageURL(hit.URL); err != nil {
			continue
		}
		encoded, err := json.Marshal(hit)
		if err != nil {
			return "", err
		}
		if len(encoded)+1 > maxOutput-out.buf.Len() {
			out.truncated = true
			break
		}
		fmt.Fprintln(&out, string(encoded))
		limit--
		if limit == 0 {
			break
		}
	}
	if out.buf.Len() == 0 && !out.truncated {
		return "No results.", nil
	}
	return out.String(), nil
}

type textPart struct {
	Value string `json:"value"`
}

func joinSearchText(parts []textPart) string {
	var out strings.Builder
	for _, part := range parts {
		out.WriteString(part.Value)
	}
	return out.String()
}

func (w webBackend) mwmbl(ctx context.Context, query string) ([]searchHit, error) {
	params := url.Values{"s": {query}}
	var response []struct {
		URL            string
		Title, Extract []textPart
	}
	if err := w.requestJSON(ctx, w.searchURL+"?"+params.Encode(), nil, &response); err != nil {
		return nil, err
	}
	hits := make([]searchHit, 0, len(response))
	for _, hit := range response {
		hits = append(hits, searchHit{hit.URL, joinSearchText(hit.Title), joinSearchText(hit.Extract)})
	}
	return hits, nil
}

type fetchQuery struct {
	URL string `json:"url"`
}

func pageURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 8192 || u == nil || (u.Scheme != "https" && u.Scheme != "http") ||
		u.Hostname() == "" || u.User != nil || (u.Port() != "" && u.Port() != "80" && u.Port() != "443") {
		return nil, errors.New("a public HTTP or HTTPS URL without credentials is required")
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !publicIP(ip) {
		return nil, errors.New("non-public web addresses are unavailable")
	}
	u.Fragment = ""
	return u, nil
}

func (w webBackend) fetch(ctx context.Context, _ string, args fetchQuery) (string, error) {
	target, err := pageURL(args.URL)
	if err != nil {
		return "", err
	}
	var out cappedOutput
	if w.fetchURL != "" {
		var page struct{ Title, Content string }
		if err := w.requestJSON(ctx, w.fetchURL, args, &page); err != nil {
			return "", err
		}
		if page.Content == "" {
			return "", errors.New("DeepSeek returned no page content")
		}
		fmt.Fprintln(&out, page.Title)
		fmt.Fprint(&out, page.Content)
		return out.String(), nil
	}
	body, media, err := w.request(ctx, target.String(), nil, "text/html, text/plain, text/markdown, application/json")
	if err != nil {
		return "", err
	}
	switch {
	case media == "text/html" || media == "application/xhtml+xml":
		if err := extractHTML(ctx, body, &out); err != nil {
			return "", err
		}
	case media == "text/plain" || media == "text/markdown" || media == "application/json":
		out.Write(body)
	default:
		return "", fmt.Errorf("unsupported page content type %q", media)
	}
	return out.String(), nil
}

func extractHTML(ctx context.Context, body []byte, out *cappedOutput) error {
	tokens := html.NewTokenizer(bytes.NewReader(body))
	var skip string
	pre := false
	for !out.truncated {
		if err := ctx.Err(); err != nil {
			return err
		}
		kind := tokens.Next()
		switch kind {
		case html.ErrorToken:
			if tokens.Err() != io.EOF {
				return tokens.Err()
			}
			return nil
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			name, _ := tokens.TagName()
			tag := string(name)
			if skip != "" {
				if kind == html.EndTagToken && tag == skip {
					skip = ""
				}
				continue
			}
			end := kind == html.EndTagToken
			switch tag {
			case "script", "style", "noscript", "svg", "template":
				if kind == html.StartTagToken {
					skip = tag
				}
			case "pre":
				pre = !end
				out.Write([]byte("\n"))
			case "title", "p", "div", "li", "tr", "h1", "h2", "h3", "h4", "br", "section", "article":
				out.Write([]byte("\n"))
			}
		case html.TextToken:
			if skip != "" {
				continue
			}
			text := tokens.Text()
			if pre {
				out.Write(text)
			} else {
				fmt.Fprint(out, strings.Join(strings.Fields(string(text)), " "), " ")
			}
		}
	}
	return nil
}

func (w webBackend) requestJSON(ctx context.Context, destination string, payload, response any) error {
	body, _, err := w.request(ctx, destination, payload, "application/json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, response); err != nil {
		return errors.New("web service returned invalid JSON")
	}
	return nil
}

func (w webBackend) request(ctx context.Context, destination string, payload any, accept string) ([]byte, string, error) {
	method := http.MethodGet
	var reader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, "", err
		}
		method, reader = http.MethodPost, bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, destination, reader)
	if err != nil {
		return nil, "", errors.New("invalid web request")
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "Gamma")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+w.key)
	}
	resp, err := w.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, "", fmt.Errorf("web request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("web request returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxWebBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(raw) > maxWebBytes {
		return nil, "", errors.New("web response exceeds 2 MiB")
	}
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return raw, media, nil
}

var nonPublicIPv4 = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
}
var globalIPv6 = netip.MustParsePrefix("2000::/3")
var reservedIPv6 = []netip.Prefix{
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
}

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" {
		return false
	}
	denied := nonPublicIPv4
	if ip.Is6() {
		if !globalIPv6.Contains(ip) {
			return false
		}
		denied = reservedIPv6
	}
	for _, network := range denied {
		if network.Contains(ip) {
			return false
		}
	}
	return true
}

func dialPublicWeb(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	dialer := net.Dialer{Timeout: 3 * time.Second}
	var lastErr error
	for _, ip := range ips {
		if !publicIP(ip) {
			continue
		}
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("hostname does not resolve to a public address")
}
