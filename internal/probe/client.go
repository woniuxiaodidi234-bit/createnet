package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/tlspin"
)

// ErrUnauthorized means the hub rejected the probe token.
var ErrUnauthorized = errors.New("汇总端拒绝了探针令牌（令牌无效或探针已被删除）")

// hubClient talks to the hub's probe API.
type hubClient struct {
	base  string
	token string
	http  *http.Client
}

func newHubClient(cfg Config) *hubClient {
	tr := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig:     tlspin.ClientConfig(cfg.Pin),
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     90 * time.Second,
	}
	return &hubClient{base: cfg.Hub, token: cfg.Token, http: &http.Client{Transport: tr}}
}

func (c *hubClient) do(ctx context.Context, method, path string, in, out any, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("汇总端返回 %d: %s", resp.StatusCode, bytes.TrimSpace(msg))
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *hubClient) hello(ctx context.Context, h proto.Hello) (proto.HelloResp, error) {
	var r proto.HelloResp
	err := c.do(ctx, http.MethodPost, "/api/probe/hello", h, &r, 20*time.Second)
	return r, err
}

func (c *hubClient) poll(ctx context.Context, version int64) (proto.PollResp, error) {
	var r proto.PollResp
	err := c.do(ctx, http.MethodGet, "/api/probe/poll?v="+strconv.FormatInt(version, 10), nil, &r, 45*time.Second)
	return r, err
}

func (c *hubClient) results(ctx context.Context, r proto.Results) error {
	return c.do(ctx, http.MethodPost, "/api/probe/results", r, nil, 60*time.Second)
}

func (c *hubClient) jobResult(ctx context.Context, id int64, r proto.JobResult) error {
	return c.do(ctx, http.MethodPost, "/api/probe/jobs/"+strconv.FormatInt(id, 10), r, nil, 30*time.Second)
}
