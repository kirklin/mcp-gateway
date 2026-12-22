package gateway

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

const stateTTL = 10 * time.Minute

const (
	phaseConfirm  = "confirm"  // 网关在等用户确认
	phaseUpstream = "upstream" // 上游 MCP server 在等用户输入
)

// state 是多轮交互的进度，交给客户端保管、下一轮带回来。
// 网关自己不存，所以下一轮落到哪个副本都能接着处理。
type state struct {
	User, Agent, Server, Tool string
	Via                       []string
	Args                      [32]byte // 参数摘要：确认的是哪组参数，就只能执行哪组
	Phase                     string
	Upstream                  string // 上游自己的 requestState，原样包在里面
	ID                        string // 只能用一次
	Expires                   int64
}

// seal 加密并防篡改：客户端看不懂，也改不了。
func (g *Gateway) seal(s state) string {
	s.ID = rand.Text()
	s.Expires = time.Now().Add(stateTTL).Unix()
	plain, _ := json.Marshal(s) // 都是基本类型，不会失败
	return encode(g.aead.Seal(nil, nil, plain, nil))
}

func encode(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// unseal 只接受同一个人、同一个工具、同一组参数、没过期的状态。
func (g *Gateway) unseal(token string, want state) (state, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return state{}, err
	}
	plain, err := g.aead.Open(nil, nil, raw, nil)
	if err != nil {
		return state{}, err
	}
	var s state
	if err := json.Unmarshal(plain, &s); err != nil {
		return state{}, err
	}
	same := s.User == want.User && s.Agent == want.Agent && slices.Equal(s.Via, want.Via) && s.Server == want.Server && s.Tool == want.Tool && s.Args == want.Args
	if !same || time.Now().Unix() > s.Expires {
		return state{}, errors.New("状态与请求不一致，或已过期")
	}
	return s, nil
}
