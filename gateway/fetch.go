package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// maxFetch 是接口定义和服务目录的大小上限。
const maxFetch = 20 << 20

// StatusError 是对方返回的错误状态。
type StatusError int

func (e StatusError) Error() string {
	if e == http.StatusNotFound {
		return "上游服务返回404，请检查地址"
	}
	return fmt.Sprintf("上游服务返回%d", int(e))
}

// Apply 把凭证加进请求，同名的一律以凭证为准。
func (c Credential) Apply(req *http.Request) {
	for k, v := range c.Header {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}
	if len(c.Query) > 0 {
		q := req.URL.Query()
		for k, v := range c.Query {
			q[k] = v
		}
		req.URL.RawQuery = q.Encode()
	}
}

// Fetch 读一个网址的内容，例如接口定义或服务目录。对方不认凭证时返回 ErrUnauthorized。
func Fetch(ctx context.Context, client *http.Client, addr string, cred Credential, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)
	if err != nil {
		return nil, err
	}
	cred.Apply(req)
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", ClientName)
	res, err := client.Do(req)
	if u := (*url.Error)(nil); errors.As(err, &u) {
		return nil, u.Err // 外面那层写着完整的网址，参数里可能有凭证
	} else if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, ErrUnauthorized
	default:
		return nil, StatusError(res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxFetch+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxFetch {
		return nil, fmt.Errorf("内容超过%dMB", maxFetch>>20)
	}
	return raw, nil
}
