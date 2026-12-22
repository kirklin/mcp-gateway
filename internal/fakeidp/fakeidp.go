// Package fakeidp 是测试用的登录系统兼授权服务器。跳转、PKCE、换令牌、刷新、签名都是真的，只是不用人去点同意。
package fakeidp

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// IDP 是一个跑起来的假登录系统。
type IDP struct {
	*httptest.Server
	key *ecdsa.PrivateKey

	mu        sync.Mutex
	user      map[string]any // 现在登录着的人
	clients   map[string]string
	redirects map[string][]string
	codes     map[string]code
	access    map[string]string // 令牌 → 是谁的
	refresh   map[string]string
	ttl       time.Duration

	Registered int // 注册过几次客户端
	Refreshed  int // 刷新过几次
	Resources  []string
}

type code struct {
	client, redirect, challenge, nonce, sub string
	claims                                  map[string]any
}

func New(t testing.TB) *IDP {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p := &IDP{key: key, clients: map[string]string{"gateway": "gateway-secret"}, redirects: map[string][]string{}, codes: map[string]code{},
		access: map[string]string{}, refresh: map[string]string{}, ttl: time.Hour, user: map[string]any{"sub": "1"}}
	mux := http.NewServeMux()
	meta := func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, map[string]any{
			"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token", "jwks_uri": p.URL + "/jwks",
			"registration_endpoint": p.URL + "/register", "response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"},
			"grant_types_supported":                 []string{"authorization_code", "refresh_token", "client_credentials"},
			"id_token_signing_alg_values_supported": []string{"ES256"}, "code_challenge_methods_supported": []string{"S256"},
			"token_endpoint_auth_methods_supported":          []string{"client_secret_basic", "client_secret_post", "none"},
			"authorization_response_iss_parameter_supported": true, "scopes_supported": []string{"openid", "email", "read", "offline_access"},
		})
	}
	mux.HandleFunc("GET /.well-known/openid-configuration", meta)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", meta)
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &p.key.PublicKey, KeyID: "k1", Algorithm: "ES256", Use: "sig"}}})
	})
	mux.HandleFunc("GET /authorize", p.authorize)
	mux.HandleFunc("POST /token", p.token)
	mux.HandleFunc("POST /register", p.register)
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

// Login 换一个人登录。claims 里要有 sub。
func (p *IDP) Login(claims map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.user = claims
}

// SetTTL 改之后发出的令牌的有效期。
func (p *IDP) SetTTL(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ttl = d
}

// Expire 让发出去的访问令牌全部失效，刷新令牌还能用。
func (p *IDP) Expire() {
	p.mu.Lock()
	defer p.mu.Unlock()
	clear(p.access)
}

// Revoke 让发出去的令牌全部失效，要重新授权。
func (p *IDP) Revoke() {
	p.mu.Lock()
	defer p.mu.Unlock()
	clear(p.access)
	clear(p.refresh)
}

// Who 报告访问令牌是谁的。无效就返回空。
func (p *IDP) Who(token string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.access[token]
}

// Sign 签一个 JWT，没写的字段用默认值。
func (p *IDP) Sign(t testing.TB, claims map[string]any) string {
	all := map[string]any{"iss": p.URL, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()}
	maps.Copy(all, claims)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: p.key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "k1"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := jwt.Signed(signer).Claims(all).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func (p *IDP) authorize(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	q := r.URL.Query()
	back, err := url.Parse(q.Get("redirect_uri"))
	if _, ok := p.clients[q.Get("client_id")]; !ok || err != nil {
		http.Error(w, "unknown client", 400)
		return
	}
	if want := p.redirects[q.Get("client_id")]; want != nil && !slices.Contains(want, q.Get("redirect_uri")) {
		http.Error(w, "wrong redirect", 400)
		return
	}
	if q.Get("code_challenge_method") != "S256" {
		http.Error(w, "PKCE required", 400)
		return
	}
	p.Resources = append(p.Resources, q.Get("resource"))
	sub, _ := p.user["sub"].(string)
	id := rand.Text()
	p.codes[id] = code{client: q.Get("client_id"), redirect: q.Get("redirect_uri"), challenge: q.Get("code_challenge"), nonce: q.Get("nonce"), sub: sub, claims: p.user}
	back.RawQuery = url.Values{"code": {id}, "state": {q.Get("state")}, "iss": {p.URL}}.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

func (p *IDP) token(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	id, secret, basic := r.BasicAuth()
	if basic {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	} else {
		id, secret = r.PostFormValue("client_id"), r.PostFormValue("client_secret")
	}
	if want, ok := p.clients[id]; !ok || want != secret {
		reply(w, 401, map[string]any{"error": "invalid_client"})
		return
	}
	out := map[string]any{"token_type": "Bearer", "expires_in": int(p.ttl.Seconds())}
	var sub string
	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		c, ok := p.codes[r.PostFormValue("code")]
		delete(p.codes, r.PostFormValue("code"))
		sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
		if !ok || c.client != id || c.redirect != r.PostFormValue("redirect_uri") || c.challenge != base64.RawURLEncoding.EncodeToString(sum[:]) {
			reply(w, 400, map[string]any{"error": "invalid_grant"})
			return
		}
		sub = c.sub
		claims := map[string]any{"iss": p.URL, "aud": id, "nonce": c.nonce, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()}
		maps.Copy(claims, c.claims)
		signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: p.key}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
		out["id_token"], _ = jwt.Signed(signer).Claims(claims).Serialize()
	case "refresh_token":
		old := r.PostFormValue("refresh_token")
		if sub = p.refresh[old]; sub == "" {
			reply(w, 400, map[string]any{"error": "invalid_grant"})
			return
		}
		delete(p.refresh, old) // 用一次就换新的。网关要是同时刷新两次，第二次就会失败
		p.Refreshed++
	case "client_credentials":
		sub = "client:" + id
	default:
		reply(w, 400, map[string]any{"error": "unsupported_grant_type"})
		return
	}
	access := "at_" + rand.Text()
	p.access[access] = sub
	out["access_token"] = access
	if r.PostFormValue("grant_type") != "client_credentials" {
		refresh := "rt_" + rand.Text()
		p.refresh[refresh] = sub
		out["refresh_token"] = refresh
	}
	reply(w, 200, out)
}

func (p *IDP) register(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var in map[string]any
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		reply(w, 400, map[string]any{"error": "invalid_client_metadata"})
		return
	}
	id := "dyn_" + rand.Text()
	in["client_id"], in["client_secret"] = id, "s_"+rand.Text()
	p.clients[id] = in["client_secret"].(string)
	list, _ := in["redirect_uris"].([]any)
	for _, u := range list {
		u, _ := u.(string)
		p.redirects[id] = append(p.redirects[id], u)
	}
	p.Registered++
	reply(w, 201, in)
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
