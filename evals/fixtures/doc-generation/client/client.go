// Package client provides a tiny HTTP JSON client.
package client

import (
	"context"
	"fmt"
	"io"
	"net/http"
)

// Client sends requests to a fixed base URL.
type Client struct{ baseURL string }

// New creates a client. baseURL must not have a trailing slash.
func New(baseURL string) *Client { return &Client{baseURL: baseURL} }

// Get fetches path and returns the response body.
func (c *Client) Get(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status: %s", resp.Status)
	}
	return readAll(resp)
}

func readAll(resp *http.Response) ([]byte, error) {
	var body []byte
	buf := make([]byte, 1024)
	for {
		n, err := resp.Body.Read(buf)
		body = append(body, buf[:n]...)
		if err != nil {
			if err == io.EOF {
				return body, nil
			}
			return nil, err
		}
	}
}
