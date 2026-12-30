package providers

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/openai/openai-go/v3/option"
)

// The SDK constructors for individual services accept only explicit options.
// Avoid the top-level clients' default credentials, profiles and extra headers.
func (e endpoint) openAIOptions(key string) []option.RequestOption {
	opts := []option.RequestOption{
		option.WithBaseURL(e.BaseURL),
		option.WithHTTPClient(e.client()),
		option.WithMaxRetries(0),
	}
	if key != "" {
		opts = append(opts, option.WithAPIKey(key))
	}
	return opts
}

type client struct {
	http   *http.Client
	stream bool
	chat   bool
}

func (e endpoint) client() client {
	return client{http: &http.Client{
		Timeout:       90 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, stream: e.OnText != nil, chat: e.Protocol == ChatCompletions}
}

func (c client) Do(req *http.Request) (*http.Response, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, ErrTransport
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, StatusError(resp.StatusCode)
	}
	want := "application/json"
	if c.stream {
		want = "text/event-stream"
	}
	if kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); kind != want {
		resp.Body.Close()
		return nil, ErrResponse
	}
	resp.Body = http.MaxBytesReader(nil, resp.Body, 4<<20)
	if c.stream && c.chat {
		resp.Body = chatBody{resp.Body}
	}
	return resp, nil
}

// The Chat SDK ends normally on [DONE] or raw EOF. A bare EOF can also be
// a connection lost after a tool request, so surface it as a failed read.
type chatBody struct{ io.ReadCloser }

func (b chatBody) Read(buf []byte) (int, error) {
	n, err := b.ReadCloser.Read(buf)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

func publicError(err error) error {
	var status StatusError
	switch {
	case errors.As(err, &status):
		return status
	case errors.Is(err, ErrTransport):
		return ErrTransport
	default:
		return ErrResponse
	}
}
