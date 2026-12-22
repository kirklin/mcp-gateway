package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

const specVersion = "2026-07-28"

// Handler 返回网关的 HTTP 入口。每个 MCP Server 一个地址：/{server}/mcp。
func (g *Gateway) Handler() http.Handler {
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		// 每个请求都重新取一次，所以换版本不用重启，也不影响在途请求。
		if r.PathValue("server") == DiscoverSlug {
			return g.discover
		}
		if s := g.current.Load().servers[r.PathValue("server")]; s != nil {
			return s.mcp
		}
		return nil
	}, &mcp.StreamableHTTPOptions{
		Stateless:                    true, // SDK 只有开了它才会说 2026-07-28
		JSONResponse:                 true,
		PropagateRequestCancellation: true, // 客户端断开，后端调用也跟着取消
	})
	mux := http.NewServeMux()
	mux.Handle("/{server}/mcp", g.authenticate(limitBody(h)))
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/{server}/mcp", func(w http.ResponseWriter, r *http.Request) {
		auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
			Resource:               g.resource(r),
			AuthorizationServers:   g.cfg.AuthServers,
			BearerMethodsSupported: []string{"header"},
		}).ServeHTTP(w, r)
	})
	return http.NewCrossOriginProtection().Handler(mux) // 规范要求校验 Origin
}

func (g *Gateway) resource(r *http.Request) string {
	return g.cfg.BaseURL + "/" + r.PathValue("server") + "/mcp"
}

func (g *Gateway) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verify := func(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
			c, expires, err := g.cfg.Verify(ctx, token, g.resource(r))
			if errors.Is(err, ErrUnavailable) {
				return nil, ErrUnavailable // 细节不给外人看
			} else if err != nil {
				return nil, fmt.Errorf("%w: %v", auth.ErrInvalidToken, err)
			}
			return &auth.TokenInfo{UserID: c.User, Expiration: expires, Extra: map[string]any{"caller": c}}, nil
		}
		auth.RequireBearerToken(verify, &auth.RequireBearerTokenOptions{
			ResourceMetadataURL: g.cfg.BaseURL + "/.well-known/oauth-protected-resource/" + r.PathValue("server") + "/mcp",
		})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if slug := r.PathValue("server"); slug != DiscoverSlug && g.current.Load().servers[slug] == nil {
				http.Error(w, "该 MCP Server 不存在或未发布", http.StatusNotFound)
				return
			}
			next.ServeHTTP(w, r)
		})).ServeHTTP(w, r)
	})
}

func callerOf(e *mcp.RequestExtra) Caller {
	if e == nil || e.TokenInfo == nil {
		return Caller{}
	}
	c, _ := e.TokenInfo.Extra["caller"].(Caller)
	return c
}

func (g *Gateway) newMCPServer(s Server, tools map[string]*tool) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: s.Slug, Version: strconv.Itoa(s.Version)}, &mcp.ServerOptions{
		Instructions: s.Instructions,
		// 不推送列表变更：客户端按 ttlMs 过期重取就够了，网关也不用维持长连接。
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
			c.TTLMs = 60_000
			c.CacheScope = "private" // SDK 默认是 public，但这里的列表因人而异，不能被共享缓存
		},
	})
	for _, t := range tools {
		srv.AddTool(t.listed, g.handle(s.Slug, t))
	}
	srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			if list, ok := res.(*mcp.ListToolsResult); ok && err == nil {
				visible := []*mcp.Tool{}
				allow := g.cfg.Allow(callerOf(req.GetExtra()))
				for _, t := range list.Tools {
					if allow(s.Slug, tools[t.Name].Published) {
						visible = append(visible, t)
					}
				}
				list.Tools = visible
			}
			return res, err
		}
	})
	return srv
}

func (g *Gateway) handle(slug string, t *tool) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (res *mcp.CallToolResult, err error) {
		c := callerOf(req.Extra)
		e := Event{Time: time.Now(), User: c.User, Agent: c.Agent, Via: c.Via, Server: slug, Tool: t.Name, Write: t.Write, Version: t.version, Trace: traceID(req.Params.Meta)}
		defer func() {
			if r := recover(); r != nil { // 某个协议的代码有 bug，不能拖垮整个进程
				res, err = t.failed(""), nil
				slog.Error("处理调用时发生 panic", "server", slug, "tool", t.Name, "error", r, "stack", string(debug.Stack()))
				e.Outcome, e.Detail = "failed", fmt.Sprintf("程序错误：%v", r)
			}
			e.Duration = time.Since(e.Time)
			g.cfg.Audit(e)
		}()
		res, e.Outcome, e.Detail, err = g.run(ctx, c, slug, t, req)
		if res != nil && res.Content == nil {
			res.Content = []mcp.Content{} // 要用户确认时没有内容，SDK 会写成 null
		}
		return res, err
	}
}

// run 是一次调用的全过程：授权 → 限流 → 校验参数 → 熔断 → 下游凭证 → 用户确认 → 调后端 → 裁剪和隐藏敏感信息。
func (g *Gateway) run(ctx context.Context, caller Caller, slug string, t *tool, req *mcp.CallToolRequest) (res *mcp.CallToolResult, outcome, detail string, err error) {
	if !g.cfg.Allow(caller)(slug, t.Published) {
		// 和"工具不存在"回同样的错，不暴露它存在。
		return nil, "denied", "", &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf("unknown tool %q", t.Name)}
	}
	perMin := t.RatePerMin
	def(&perMin, g.cfg.RatePerMin)
	if wait := g.limits.Take(caller.User+" "+slug+"/"+t.Name, perMin); wait > 0 {
		return toolError(fmt.Sprintf("已触发限流，请%d秒后重试。", int(wait.Seconds())+1)), "limited", "", nil
	}
	shown, args, fields, err := t.arguments(req.Params.Arguments)
	if err != nil {
		return toolError(err.Error()), "invalid", "", nil
	}
	if g.breaker.open(t.circuit()) { // 趁还没打扰用户，也没用掉他的确认，先挡下来
		return toolError(pausedText), "broken", "", nil
	}

	if t.Confirm != "" && caller.Alone() { // 没有人可以问，智能体自己答应的不算数
		return toolError("该操作需用户确认，不支持以机器身份调用。"), "invalid", "机器身份调用，无法确认", nil
	}

	here := state{User: caller.User, Agent: caller.Agent, Via: caller.Via, Server: slug, Tool: t.Name, Args: sha256.Sum256(args)}
	var prev state // 上一轮的进度。第一轮是空的
	if req.Params.RequestState != "" {
		prev, err = g.unseal(req.Params.RequestState, here)
		if err != nil {
			return toolError("确认已失效，操作未执行，请重新发起。"), "stale", "", nil
		}
		if first, err := g.cfg.Once(ctx, prev.ID, stateTTL); err != nil {
			return toolError("暂无法校验确认结果，操作未执行，请稍后重试。"), "failed", "校验确认结果：" + Reason(err), nil
		} else if !first {
			return toolError("确认已失效，操作未执行，请重新发起。"), "stale", "", nil
		}
	}
	// 其他阶段的回答不是给网关的，上游也可能用 login、confirm 当键。
	answer := func(key string) *mcp.ElicitResult {
		if prev.Phase != "" {
			return nil
		}
		a, _ := req.Params.InputResponses[key].(*mcp.ElicitResult)
		return a
	}

	login := answer("login")
	if login != nil && login.Action != "accept" {
		return toolError("用户未授权第三方服务，操作未执行。"), "declined", "login", nil
	}
	cred, err := g.credentials(ctx, caller, slug, t.Tool, login != nil)
	if need := (*NeedsLogin)(nil); errors.As(err, &need) {
		return askOpen(req, "login", need.URL, "需先授权第三方服务，授权后将自动继续。", "需先授权第三方服务，操作未执行。请用户在浏览器中打开以下地址，授权后再次调用："), "asked", "login", nil
	} else if errors.Is(err, ErrNoUser) {
		return toolError("该服务需用户授权，不支持以机器身份调用。"), "invalid", ErrNoUser.Error(), nil
	} else if err != nil {
		return toolError("获取上游凭证失败，操作未执行，请联系管理员。"), "failed", "获取凭证失败：" + Reason(err), nil
	}

	confirm := t.Confirm
	if confirm == ConfirmClient && !canConfirm(req) && g.cfg.Approve != nil {
		confirm = ConfirmPage // 客户端不会弹窗，就请用户到网页上确认
	}
	switch {
	case prev.Phase == phaseConfirm:
		if a, _ := req.Params.InputResponses["confirm"].(*mcp.ElicitResult); a == nil || a.Action != "accept" {
			return toolError("用户已拒绝，操作未执行。"), "declined", "", nil
		}
	case prev.Phase != "": // 上游在等用户补充信息，确认早就做过了
	case confirm == ConfirmClient:
		here.Phase = phaseConfirm
		res, err := askConfirm(req, t, shown, g.seal(here))
		if err != nil || res.IsError {
			return res, "invalid", "客户端不支持确认", err
		}
		return res, "asked", "confirm", nil
	case confirm == ConfirmPage:
		if g.cfg.Approve == nil {
			return toolError("该操作需在网页中确认，网页确认未开启，操作未执行，请联系管理员。"), "failed", "未配置 Approve", nil
		}
		a := answer("confirm")
		if a != nil && a.Action != "accept" {
			return toolError("用户已拒绝，操作未执行。"), "declined", "", nil
		}
		page, err := g.approve(ctx, Approval{Caller: caller, Server: slug, Tool: t.Name, Args: shown, Digest: here.Args}, a != nil)
		switch {
		case errors.Is(err, ErrDeclined):
			return toolError("用户已拒绝，操作未执行。"), "declined", "", nil
		case err != nil:
			return toolError("暂无法确认，操作未执行，请稍后重试。"), "failed", "网页确认：" + Reason(err), nil
		case page != "":
			return askOpen(req, "confirm", page, "该操作需在网页中确认，确认后将自动继续。",
				"该操作需用户本人确认，暂未执行。请用户在浏览器中打开以下地址，允许后使用相同的参数再次调用："), "asked", "confirm", nil
		}
	}

	call := Call{Args: args, Header: withTrace(cred.Header, req.Params.Meta), Query: cred.Query, Caller: caller, Capabilities: req.ClientCapabilities()}
	if prev.Phase == phaseUpstream {
		call.InputResponses, call.RequestState = req.Params.InputResponses, prev.Upstream
	}
	out, err := g.invoke(ctx, slug, t, call, cred)
	if wire := (*jsonrpc.Error)(nil); errors.As(err, &wire) && wire.Code == mcp.CodeMissingRequiredClientCapabilities {
		return nil, "invalid", "", wire // 上游缺的能力只有客户端能补，原样转告
	}
	if need := (*NeedsLogin)(nil); errors.As(err, &need) {
		return askOpen(req, "login", need.URL, "第三方服务的授权已失效，重新授权后将自动继续。", "第三方服务的授权已失效，操作未执行。请用户在浏览器中打开以下地址，重新授权后再次调用："), "asked", "login", nil
	}
	switch {
	case errors.Is(err, errPaused):
		return toolError(pausedText), "broken", "", nil
	case err != nil && ctx.Err() != nil: // 客户端已经走了，回什么它都收不到
		return t.failed(""), "canceled", "", nil
	case errors.Is(err, ErrUnauthorized):
		return toolError("上游凭证无效，操作未执行，请联系管理员。"), "failed", err.Error(), nil
	case err != nil:
		why := Reason(err)
		return t.failed(why), "failed", why, nil
	}
	return g.finish(t, fields, here, out)
}

const pausedText = "上游服务连续失败，已熔断，操作未执行，请稍后重试。"

var errPaused = errors.New("上游服务连续失败，已熔断")

// invoke 调后端：管超时和熔断，凭证失效时换一份重试一次。
func (g *Gateway) invoke(ctx context.Context, slug string, t *tool, call Call, cred Credential) (out Result, err error) {
	if !g.breaker.enter(t.circuit()) {
		return out, errPaused
	}
	state := faulty // 中途 panic 也算故障
	defer func() { g.breaker.leave(t.circuit(), state) }()

	limited, cancel := context.WithTimeout(ctx, t.timeout())
	defer cancel()
	out, err = t.call(limited, call)
	if errors.Is(err, ErrUnauthorized) && g.cfg.Rejected != nil && g.cfg.Rejected(limited, call.Caller, t.Tool, cred) {
		// 后端不认凭证，说明请求没有执行，换一份重试是安全的，写操作也一样。
		if cred, err = g.cfg.Credentials(limited, call.Caller, slug, t.Tool); err == nil {
			tp := call.Header.Get("Traceparent")
			call.Header, call.Query = withTrace(cred.Header, mcp.Meta{"traceparent": tp}), cred.Query
			out, err = t.call(limited, call)
		}
	}
	wire := (*jsonrpc.Error)(nil)
	need := (*NeedsLogin)(nil)
	switch {
	case err == nil:
		state = healthy
	case ctx.Err() != nil, errors.Is(err, ErrUnauthorized), errors.As(err, &need), errors.As(err, &wire):
		state = unknown
	}
	return out, err
}

// finish 把后端的回答变成给模型看的结果。
func (g *Gateway) finish(t *tool, fields []string, here state, out Result) (res *mcp.CallToolResult, outcome, detail string, err error) {
	res = out.MCP
	if res != nil && (res.InputRequests != nil || res.RequestState != "") {
		here.Phase, here.Upstream = phaseUpstream, res.RequestState
		res.RequestState = g.seal(here)
		return res, "asked", "upstream", nil
	}
	if res != nil {
		t.mask.result(res)
	} else {
		if len(fields) > 0 && !out.IsError {
			picked, err := selectFields(out.JSON, fields)
			if err != nil {
				return t.tooMuch(err.Error()), t.doneOr("invalid"), "", nil
			}
			out.JSON = picked
		}
		out.JSON = t.mask.raw(out.JSON)
		res = &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.TextContent{Text: string(out.JSON)}},
			StructuredContent: out.JSON,
			IsError:           out.IsError,
		}
	}
	if n := textSize(res); n > g.cfg.MaxResultBytes {
		if res.IsError {
			return toolError("上游服务返回错误，错误内容过长，无法显示。"), "tool_error", "too large", nil
		}
		hint := "请添加筛选条件。"
		if t.Select {
			hint = "请使用 _fields 指定需要的字段，或添加筛选条件。"
		}
		return t.tooMuch(fmt.Sprintf("响应过大（%dKB），无法显示。%s", n>>10, hint)), t.doneOr("tool_error"), "too large", nil
	}
	if res.IsError {
		return res, "tool_error", "", nil
	}
	return res, "ok", "", nil
}

// failed 是没拿到后端回答时对模型说的话。除了超时，原因只进审计，里面可能有内部地址。
func (t *tool) failed(why string) *mcp.CallToolResult {
	if why != timedOut {
		why = "调用失败"
	}
	if t.Write {
		return toolError(why + "，操作可能已执行。请先查询结果，不要直接重试。")
	}
	return toolError(why + "，请稍后重试。")
}

// tooMuch 说明结果为什么没给出来。
// 写操作这时已经执行成功，绝不能报错，否则模型会再执行一遍。
func (t *tool) tooMuch(why string) *mcp.CallToolResult {
	if !t.Write {
		return toolError(why)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "操作已执行成功，请不要重复执行。" + why}}}
}

func (t *tool) doneOr(outcome string) string {
	if t.Write {
		return "ok"
	}
	return outcome
}

// textSize 是模型会读到的文字量。图片、音频不算。
func textSize(res *mcp.CallToolResult) int {
	n := 0
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			n += len(c.Text)
		case *mcp.EmbeddedResource:
			if c.Resource != nil {
				n += len(c.Resource.Text)
			}
		}
	}
	if res.StructuredContent != nil {
		b, _ := json.Marshal(res.StructuredContent)
		n = max(n, len(b)) // 结构化结果和文字是同一份内容的两种写法，取大的
	}
	return n
}

// arguments 校验模型给的参数，拆出 _fields，再合并固定参数。
// shown 不含固定参数，可以给用户看；args 是真正发给后端的。两者的键都排好了序，可以直接算摘要。
func (t *tool) arguments(raw json.RawMessage) (shown, args json.RawMessage, fields []string, err error) {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	// 解析两遍：校验库不认识 json.Number，只能用普通解析的结果；
	// 发给后端的那份要保留数字原文，否则超过 2^53 的整数会变。
	var plain, m map[string]any
	if err := errors.Join(json.Unmarshal(raw, &plain), decode(raw, &m)); err != nil {
		return nil, nil, nil, fmt.Errorf("参数格式错误，需为 JSON 对象：%w", err)
	}
	if err := t.args.Validate(plain); err != nil {
		return nil, nil, nil, fmt.Errorf("参数错误：%w", err)
	}
	if t.Select {
		list, _ := m[fieldsArg].([]any)
		for _, f := range list {
			fields = append(fields, f.(string)) // schema 已保证是字符串
		}
		delete(m, fieldsArg)
	}
	if shown, err = json.Marshal(m); err != nil {
		return nil, nil, nil, err
	}
	for path, v := range t.Fixed {
		if err := put(m, strings.Split(path, "."), v); err != nil {
			return nil, nil, nil, err
		}
	}
	args, err = json.Marshal(m)
	return shown, args, fields, err
}

// canConfirm 报告客户端会不会弹窗询问用户。
func canConfirm(req *mcp.CallToolRequest) bool {
	caps := req.ClientCapabilities()
	return req.ProtocolVersion() >= specVersion && caps != nil && caps.Elicitation != nil && (caps.Elicitation.Form != nil || caps.Elicitation.URL == nil)
}

func askConfirm(req *mcp.CallToolRequest, t *tool, args json.RawMessage, state string) (*mcp.CallToolResult, error) {
	if req.ProtocolVersion() < specVersion {
		return toolError("该操作需用户确认，客户端的 MCP 版本过低，不支持确认，操作未执行。"), nil
	}
	if !canConfirm(req) {
		data, _ := json.Marshal(mcp.MissingRequiredClientCapabilityData{RequiredCapabilities: &mcp.ClientCapabilities{
			Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}},
		}})
		return nil, &jsonrpc.Error{Code: mcp.CodeMissingRequiredClientCapabilities, Message: "该操作需用户确认，客户端需支持 elicitation", Data: data}
	}
	return &mcp.CallToolResult{
		RequestState: state,
		InputRequests: mcp.InputRequestMap{"confirm": &mcp.ElicitParams{
			Mode:            "form",
			Message:         t.question(args),
			RequestedSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		}},
	}, nil
}

// credentials 取下游凭证。wait 表示用户刚同意去授权：同意只代表愿意打开网页，
// 客户端马上就会重试，这时授权多半还没做完，所以等一会儿，免得立刻又弹一次。
func (g *Gateway) credentials(ctx context.Context, c Caller, server string, t Tool, wait bool) (cred Credential, err error) {
	g.poll(ctx, wait, func() (pending bool) {
		cred, err = g.cfg.Credentials(ctx, c, server, t)
		need := (*NeedsLogin)(nil)
		return errors.As(err, &need)
	})
	return cred, err
}

// approve 查网页确认的结果。wait 的含义同上。
func (g *Gateway) approve(ctx context.Context, a Approval, wait bool) (page string, err error) {
	g.poll(ctx, wait, func() (pending bool) {
		page, err = g.cfg.Approve(ctx, a)
		return err == nil && page != ""
	})
	return page, err
}

// poll 反复查，直到用户在网页上做完。wait 为假时只查一次。
func (g *Gateway) poll(ctx context.Context, wait bool, check func() (pending bool)) {
	for deadline := time.Now().Add(g.cfg.UserWait); check() && wait && time.Now().Before(deadline); {
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// askOpen 请用户打开一个网页。客户端不支持的话，把地址写在文字里，由模型转告。
func askOpen(req *mcp.CallToolRequest, key, url, message, plain string) *mcp.CallToolResult {
	caps := req.ClientCapabilities()
	if req.ProtocolVersion() < specVersion || caps == nil || caps.Elicitation == nil || caps.Elicitation.URL == nil {
		return toolError(plain + url)
	}
	return &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{key: &mcp.ElicitParams{Mode: "url", URL: url, Message: message}}}
}

var traceparent = regexp.MustCompile(`^[0-9a-f]{2}-[0-9a-f]{32}-[0-9a-f]{16}-[0-9a-f]{2}$`)

func traceID(meta mcp.Meta) string {
	if tp, _ := meta["traceparent"].(string); traceparent.MatchString(tp) {
		return tp[3:35]
	}
	return ""
}

// withTrace 把客户端的链路追踪上下文带给后端。
func withTrace(h http.Header, meta mcp.Meta) http.Header {
	if h = h.Clone(); h == nil {
		h = http.Header{}
	}
	if tp, _ := meta["traceparent"].(string); traceparent.MatchString(tp) {
		h.Set("Traceparent", tp)
	}
	return h
}

func toolError(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: msg}}}
}
