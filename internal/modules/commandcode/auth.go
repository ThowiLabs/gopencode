package commandcode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// Key verification: GET /alpha/whoami (the README's curl check).
// It reports whether the key is live, and whatever identity the
// gateway returns (decoded as a plain object — the shape is not
// documented). A non-200 status is an error carrying the
// gateway's message. Phase 2: implemented and tested against the
// fake server; wired into the paste-key flow in phase 4, with the
// usage view.
func (c *AlphaClient) Whoami(ctx context.Context) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/alpha/whoami", nil)
	if err != nil {
		return nil, fmt.Errorf("could not reach %s: %w", c.baseURL, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	client := c.httpClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("could not reach %s: %w", c.baseURL, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode != http.StatusOK {
		if len(body) > 0 {
			return nil, fmt.Errorf("Command Code %d: %s", resp.StatusCode, string(body))
		}
		return nil, fmt.Errorf("Command Code %d: %s", resp.StatusCode, resp.Status)
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("Command Code whoami returned an unreadable reply: %w", err)
	}
	return doc, nil
}
