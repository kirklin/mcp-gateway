// Package identity 管人和令牌：谁在用网关，他能用什么。
package identity

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"mcp-gateway/limit"
	"mcp-gateway/store"
)

// 内置角色。除了它们，还可以用任意名字当角色，只在授权策略里起作用。
const (
	Admin  = "admin"  // 什么都能做
	Editor = "editor" // 能加服务、改工具、配 MCP Server；不能审核，不能发布
	Viewer = "viewer" // 只能看
)

// Service 是身份服务。
type Service struct {
	db       *store.Store
	base     string
	oidc     *provider
	signUp   bool
	http     *http.Client // 读客户端注册信息用，只能访问公网
	internal *http.Client // 核对智能体的身份令牌用，签发方多半在公司里面
	issuers  sync.Map     // 签发方 → *provider
	keys     Keys
	known    func(slug string) bool
	tries    limit.Keyed
	tokens   tokenCache
	policies atomic.Pointer[[]Policy]
}

// Config 是身份服务的配置。
type Config struct {
	BaseURL  string
	OIDC     *OIDC        // 公司的登录系统。不配就只能用本地账号
	SignUp   bool         // 可以自己注册本地账号，要管理员审核
	HTTP     *http.Client // 访问公网用的客户端
	Internal *http.Client // 访问公司内部用的客户端
	Keys     Keys
	Known    func(slug string) bool
}

func New(db *store.Store, cfg Config) *Service {
	s := &Service{db: db, base: cfg.BaseURL, signUp: cfg.SignUp, http: cfg.HTTP, internal: cfg.Internal, keys: cfg.Keys, known: cfg.Known}
	if cfg.OIDC != nil {
		s.oidc = newProvider(*cfg.OIDC, cfg.BaseURL)
	}
	s.policies.Store(&[]Policy{})
	return s
}

// User 是一个用户。
type User struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	Local       bool       `json:"local"` // 用本地账号登录，不是 企业 IdP
	Roles       []string   `json:"roles"`
	ClaimRoles  []string   `json:"claimRoles"`
	Disabled    bool       `json:"disabled"`
	Pending     bool       `json:"pending"` // 自己注册的，待审核。这时 Disabled 一定也是真的
	Note        string     `json:"note"`    // 注册时填的姓名和部门
	CreatedAt   time.Time  `json:"createdAt"`
	LastLoginAt *time.Time `json:"lastLoginAt"`
}

const userColumns = `u.id, u.name, u.subject is null as local, u.roles, u.claim_roles, u.disabled, u.pending, u.note, u.created_at, u.last_login_at`

// All 是这个人的全部角色。
func (u *User) All() []string { return union(u.Roles, u.ClaimRoles) }

// Is 报告这个人有没有其中一个角色。管理员什么都能做。
func (u *User) Is(roles ...string) bool {
	return slices.ContainsFunc(u.All(), func(r string) bool { return r == Admin || slices.Contains(roles, r) })
}

// Owns 报告这个人是不是负责人。负责人写的是用户名，或 role:角色。
func (u *User) Owns(owners []string) bool {
	return slices.ContainsFunc(owners, func(o string) bool {
		if role, ok := strings.CutPrefix(o, "role:"); ok {
			return slices.Contains(u.All(), role)
		}
		return o == u.Name
	})
}

// CleanOwners 清理填写的负责人。用户名都是小写的，角色照原样。
func CleanOwners(owners []string) []string {
	out := []string{}
	for _, o := range owners {
		if o = strings.TrimSpace(o); !strings.HasPrefix(o, "role:") {
			o = strings.ToLower(o)
		}
		if o != "" && o != "role:" && !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}

// union 合并、去重、排序。没有内容时返回空切片，不是 nil，因为 nil 存进库里会变成 null。
func union(a, b []string) []string {
	out := append(append([]string{}, a...), b...)
	slices.Sort(out)
	return slices.Compact(out)
}

// Users 列出全部用户，待审核的排在最前面。
func (s *Service) Users(ctx context.Context) ([]User, error) {
	return store.All[User](ctx, s.db, `select `+userColumns+` from users u order by u.pending desc, u.name`)
}

func (s *Service) user(ctx context.Context, where string, args ...any) (*User, error) {
	u, err := store.One[User](ctx, s.db, `select `+userColumns+` from users u where `+where, args...)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// CreateLocal 建一个本地账号。
func (s *Service) CreateLocal(ctx context.Context, actor, name, password string, roles []string) (int64, error) {
	name, err := cleanName(name)
	if err != nil {
		return 0, err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return 0, err
	}
	if roles, err = cleanRoles(roles); err != nil {
		return 0, err
	}
	var id int64
	err = s.db.Tx(ctx, func(tx pgx.Tx) error {
		if id, err = store.Value[int64](ctx, tx, `insert into users (name, password, roles) values ($1, $2, $3) returning id`, name, hash, roles); err != nil {
			return store.Explain(err, fmt.Sprintf("用户名%q已被使用", name), "")
		}
		return store.Record(ctx, tx, actor, "添加用户", name, map[string]any{"roles": roles})
	})
	return id, err
}

// HasSignUp 报告现在能不能自己注册。
func (s *Service) HasSignUp() bool { return s.signUp }

const (
	signUpsPerMin = 5   // 同一个 IP
	maxPending    = 500 // 待审核的最多这么多，免得有人一直注册，把库塞满
)

// 自己注册时，用户名只收这些字符。别的字符里有长得像字母的，能冒充别人。
var signUpName = regexp.MustCompile(`^[a-z0-9][a-z0-9._+@-]*$`)

// SignUp 是自己注册本地账号。审核通过之前不能登录，也没有任何权限。
func (s *Service) SignUp(ctx context.Context, name, password, note, ip string) error {
	if !s.signUp {
		return store.Problemf(404, "未开放注册，请联系管理员添加账号")
	}
	name, err := cleanName(name)
	if err != nil {
		return err
	}
	if !signUpName.MatchString(name) {
		return store.Problemf(400, "用户名仅支持字母、数字和 . _ - + @，且需以字母或数字开头")
	}
	if note = cleanLabel(note, ""); note == "" {
		return store.Problemf(400, "请填写姓名和部门")
	}
	if len([]rune(password)) < minPassword { // 填错了不占次数
		return store.Problemf(400, "密码至少需要%d个字符", minPassword)
	}
	if s.tries.Take("signup "+ip, signUpsPerMin) > 0 {
		return store.Problemf(429, "操作过于频繁，请一分钟后重试")
	}
	if ready, err := store.Value[bool](ctx, s.db, `select exists (select 1 from users where not pending)`); err != nil {
		return err
	} else if !ready { // 先有管理员，才有人审核；不然注册的人会占掉 admin 这个名字
		return store.Problemf(409, "网关尚未添加管理员，暂时无法注册")
	}
	if n, err := store.Value[int](ctx, s.db, `select count(*) from users where pending`); err != nil {
		return err
	} else if n >= maxPending {
		return store.Problemf(429, "待审核的注册申请过多，请联系管理员")
	}
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into users (name, password, note, disabled, pending) values ($1, $2, $3, true, true)`, name, hash, note); err != nil {
			return store.Explain(err, fmt.Sprintf("用户名%q已被使用", name), "")
		}
		return store.Record(ctx, tx, name, "申请注册", name, map[string]any{"note": note})
	})
}

// Approve 通过一份注册申请，同时给角色。
func (s *Service) Approve(ctx context.Context, actor string, id int64, roles []string) error {
	roles, err := cleanRoles(roles)
	if err != nil {
		return err
	}
	return s.decide(ctx, actor, "通过注册申请", map[string]any{"roles": roles}, `update users set roles = $2, disabled = false, pending = false where id = $1 and pending returning name`, id, roles)
}

// Reject 驳回一份注册申请。账号直接删掉，同一个用户名可以重新申请。
func (s *Service) Reject(ctx context.Context, actor string, id int64) error {
	return s.decide(ctx, actor, "驳回注册申请", nil, `delete from users where id = $1 and pending returning name`, id)
}

func (s *Service) decide(ctx context.Context, actor, action string, detail any, sql string, args ...any) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		name, err := store.Value[string](ctx, tx, sql, args...)
		if errors.Is(err, store.ErrNone) {
			return store.Problemf(409, "该注册申请已处理，请刷新页面")
		} else if err != nil {
			return err
		}
		if err := store.Record(ctx, tx, actor, action, name, detail); err != nil {
			return err
		}
		return store.Notify(ctx, tx, store.AuthChanged)
	})
}

// Update 改角色和停用状态。停用立即生效：登录状态全部作废，令牌也不能再用。
func (s *Service) Update(ctx context.Context, actor *User, id int64, roles []string, disabled bool) error {
	roles, err := cleanRoles(roles)
	if err != nil {
		return err
	}
	if id == actor.ID && (disabled || !slices.Contains(union(roles, actor.ClaimRoles), Admin)) {
		return store.Problemf(409, "无法停用自己或移除自己的管理员角色，请由其他管理员操作")
	}
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		name, err := store.Value[string](ctx, tx, `update users set roles = $2, disabled = $3, pending = pending and $3 where id = $1 returning name`, id, roles, disabled)
		if errors.Is(err, store.ErrNone) {
			return store.Problemf(404, "该用户不存在")
		} else if err != nil {
			return err
		}
		if disabled {
			if _, err := tx.Exec(ctx, `delete from sessions where user_id = $1`, id); err != nil {
				return err
			}
		}
		if err := store.Record(ctx, tx, actor.Name, "修改用户", name, map[string]any{"roles": roles, "disabled": disabled}); err != nil {
			return err
		}
		return store.Notify(ctx, tx, store.AuthChanged)
	})
}

// SetPassword 重置本地账号的密码，并让这个人重新登录。
func (s *Service) SetPassword(ctx context.Context, actor string, id int64, password string) error {
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		name, err := store.Value[string](ctx, tx, `update users set password = $2 where id = $1 and subject is null returning name`, id, hash)
		if errors.Is(err, store.ErrNone) {
			return store.Problemf(404, "该本地账号不存在。SSO 账号请在企业 IdP 中修改密码")
		} else if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from sessions where user_id = $1`, id); err != nil {
			return err
		}
		return store.Record(ctx, tx, actor, "重置密码", name, nil)
	})
}

// ChangePassword 是用户自己改密码，要先核对旧的。
func (s *Service) ChangePassword(ctx context.Context, u *User, old, password string) error {
	hash, err := store.Value[*string](ctx, s.db, `select password from users where id = $1`, u.ID)
	if err != nil {
		return err
	}
	if s.tries.Take("password "+u.Name, triesPerMin) > 0 {
		return store.Problemf(429, "操作过于频繁，请一分钟后重试")
	}
	if hash == nil || !checkPassword(*hash, old) {
		return store.Problemf(400, "当前密码错误")
	}
	return s.SetPassword(ctx, u.Name, u.ID, password)
}

const triesPerMin = 10

// Login 核对本地账号的密码。name 和 ip 用来限制尝试次数。
func (s *Service) Login(ctx context.Context, name, password, ip string) (*User, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if s.tries.Take("name "+name, triesPerMin) > 0 || s.tries.Take("ip "+ip, 3*triesPerMin) > 0 {
		return nil, store.Problemf(429, "操作过于频繁，请一分钟后重试")
	}
	row, err := store.One[struct {
		ID       int64
		Password *string
		Disabled bool
		Pending  bool
	}](ctx, s.db, `select id, password, disabled, pending from users where name = $1`, name)
	if err != nil && !errors.Is(err, store.ErrNone) {
		return nil, err
	}
	hash := nobody() // 没有这个人也照样算一遍，不让人从快慢看出账号存不存在
	if row.Password != nil {
		hash = *row.Password
	}
	ok := checkPassword(hash, password) && row.Password != nil
	if ok && row.Pending { // 密码对了才说，不然谁都能查哪些人在申请
		return nil, store.Problemf(403, "账号正在等待管理员审核，通过后即可登录")
	}
	if !ok || row.Disabled {
		return nil, store.Problemf(401, "用户名或密码错误")
	}
	return s.loggedIn(ctx, row.ID)
}

// HasPassword 报告一个本地账号现在的密码是不是这个。不限次数，也不算登录，只给本机试用的启动提示用。
func (s *Service) HasPassword(ctx context.Context, name, password string) (bool, error) {
	hash, err := store.Value[*string](ctx, s.db, `select password from users where name = $1`, name)
	if errors.Is(err, store.ErrNone) {
		return false, nil
	}
	return hash != nil && checkPassword(*hash, password), err
}

func (s *Service) loggedIn(ctx context.Context, id int64) (*User, error) {
	if _, err := s.db.Exec(ctx, `update users set last_login_at = now() where id = $1`, id); err != nil {
		return nil, err
	}
	return s.user(ctx, `u.id = $1`, id)
}

// SessionTTL 是登录一次能用多久。
const SessionTTL = 12 * time.Hour

// NewSession 建一个登录状态，返回要放进 cookie 的值。
func (s *Service) NewSession(ctx context.Context, user int64) (string, error) {
	token := rand.Text()
	_, err := s.db.Exec(ctx, `insert into sessions (hash, user_id, expires_at) values ($1, $2, now() + $3::interval)`, digest(token), user, SessionTTL)
	return token, err
}

// Session 查出登录的人。没登录或已过期时返回 nil。
func (s *Service) Session(ctx context.Context, token string) (*User, error) {
	if token == "" {
		return nil, nil
	}
	u, err := s.user(ctx, `not u.disabled and u.id = (select user_id from sessions where hash = $1 and expires_at > now())`, digest(token))
	if errors.Is(err, store.ErrNone) {
		return nil, nil
	}
	return u, err
}

func (s *Service) EndSession(ctx context.Context, token string) error {
	_, err := s.db.Exec(ctx, `delete from sessions where hash = $1`, digest(token))
	return err
}

// digest 是令牌在库里的样子。令牌本身是足够长的随机数，不需要加盐，也不需要慢哈希。
func digest(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

const minPassword = 10

var pbkdfRounds = 600_000 // OWASP 建议的次数。测试里会调低

// nobody 是一个谁也不知道密码的摘要。
var nobody = sync.OnceValue(func() string {
	hash, _ := hashPassword(rand.Text())
	return hash
})

func hashPassword(password string) (string, error) {
	if len([]rune(password)) < minPassword {
		return "", store.Problemf(400, "密码至少需要%d个字符", minPassword)
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	key, err := pbkdf2.Key(sha256.New, password, salt, pbkdfRounds, 32)
	if err != nil {
		return "", err
	}
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", pbkdfRounds, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

func checkPassword(stored, password string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	rounds, err := strconv.Atoi(parts[1])
	salt, err2 := base64.RawStdEncoding.DecodeString(parts[2])
	want, err3 := base64.RawStdEncoding.DecodeString(parts[3])
	if errors.Join(err, err2, err3) != nil || rounds < 1 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, rounds, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

// cleanName 统一成小写。同一个邮箱大小写不同，不能算两个人。
func cleanName(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || len(s) > 200 || strings.ContainsFunc(s, func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) }) {
		return "", store.Problemf(400, "用户名不能为空，且不能包含空格")
	}
	if strings.HasPrefix(s, "@") { // 这种写法留给注册过的智能体
		return "", store.Problemf(400, "用户名不能以 @ 开头")
	}
	return s, nil
}

func cleanRoles(roles []string) ([]string, error) {
	out := []string{}
	for _, r := range roles {
		if r = strings.TrimSpace(r); r == "" {
			continue
		}
		if len(r) > 100 || strings.ContainsFunc(r, unicode.IsControl) {
			return nil, store.Problemf(400, "角色名%q无效", r)
		}
		out = append(out, r)
	}
	return union(out, nil), nil
}

// cleanLabel 处理别人报上来、要显示给人看的名字，例如客户端的名字。开头的 @ 要去掉，那是注册过的智能体的写法。
func cleanLabel(s, fallback string) string {
	s = strings.TrimSpace(strings.TrimLeft(strings.Map(func(c rune) rune {
		if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) { // Cf 里有能把文字倒过来显示的字符
			return -1
		}
		return c
	}, s), "@＠﹫ \u3000"))
	if s == "" {
		s = fallback
	}
	if r := []rune(s); len(r) > 60 {
		s = string(r[:60])
	}
	return s
}
