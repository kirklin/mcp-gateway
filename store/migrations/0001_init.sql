-- 身份 ------------------------------------------------------------------

create table users (
	id            bigint generated always as identity primary key,
	name          text not null unique,            -- 登录名，也是授权策略里用的名字
	subject       text unique,                     -- 公司登录系统里的编号；本地账号为空
	password      text,                            -- 密码摘要；用公司登录系统的人为空
	roles         text[] not null default '{}',    -- 在这里手工给的角色
	claim_roles   text[] not null default '{}',    -- 上次登录时，公司登录系统给的角色
	disabled      boolean not null default false,
	created_at    timestamptz not null default now(),
	last_login_at timestamptz
);

-- 管理界面的登录状态。只存摘要，库泄露了也没法拿去登录。
create table sessions (
	hash       bytea primary key,
	user_id    bigint not null references users on delete cascade,
	expires_at timestamptz not null
);
create index on sessions (user_id);

-- agent 用的令牌：自己建的（personal），或客户端走浏览器登录拿到的（access、refresh）。
create table tokens (
	id         bigint generated always as identity primary key,
	hash       bytea not null unique,
	user_id    bigint not null references users on delete cascade,
	kind       text not null check (kind in ('personal', 'access', 'refresh')),
	name       text not null,                      -- agent 的名字
	client_id  text,                               -- 哪个客户端拿到的
	resource   text,                               -- 只能用在这个 server 上；personal 为空
	servers    text[],                             -- personal 可以限定 server；空表示不限
	grant_id   text,                               -- 同一次登录发出的令牌，撤销时一起撤
	expires_at timestamptz not null,
	used_at    timestamptz,
	created_at timestamptz not null default now()
);
create index on tokens (user_id);
create index on tokens (grant_id);

-- 自己登记进来的 MCP 客户端，都是没有密钥的公开客户端。
create table clients (
	id            text primary key,
	name          text not null,
	redirect_uris text[] not null,
	created_at    timestamptz not null default now()
);

create table policies (
	id         bigint generated always as identity primary key,
	subject    text not null,                      -- *、user:名字 或 role:角色
	agent      text not null default '*',          -- 下面三个都能用 * 和 ? 做通配
	server     text not null default '*',
	tool       text not null default '*',
	access     text not null check (access in ('all', 'read', 'write')),
	effect     text not null check (effect in ('allow', 'deny')),
	note       text not null default '',
	created_by text not null,
	created_at timestamptz not null default now()
);

-- 凭证 ------------------------------------------------------------------

create table credentials (
	id         bigint generated always as identity primary key,
	name       text not null unique,
	kind       text not null check (kind in ('header', 'query', 'jwt', 'client', 'user')),
	hosts      text[] not null,                    -- 只发给这些主机
	config     jsonb not null default '{}',        -- 不敏感的部分
	secret     bytea,                              -- 加密后的密钥
	updated_by text not null,
	updated_at timestamptz not null default now()
);

-- 每个人在第三方那里的授权。
create table connections (
	user_id       bigint not null references users on delete cascade,
	credential_id bigint not null references credentials on delete cascade,
	token         bytea not null,                  -- 加密后的令牌
	created_at    timestamptz not null default now(),
	updated_at    timestamptz not null default now(),
	primary key (user_id, credential_id)
);

-- 网关给后端签令牌用的密钥。
create table signing_keys (
	kid        text primary key,
	private    bytea not null,                     -- 加密后的私钥
	created_at timestamptz not null default now()
);

-- 工具 ------------------------------------------------------------------

create table sources (
	id            bigint generated always as identity primary key,
	name          text not null unique,
	protocol      text not null,
	url           text not null default '',
	document      bytea,                           -- 直接给出的接口文档，有它就不去 url 读
	options       jsonb not null default '{}',
	credential_id bigint references credentials,
	import_user   bigint references users on delete set null, -- 凭证要每个人自己授权时，用谁的授权去读接口文档
	owners        text[] not null default '{}',    -- 负责人，可以审核这个服务的工具
	every_minutes int not null default 60 check (every_minutes >= 0), -- 多久检查一次，0 表示不自动检查
	next_check_at timestamptz,
	checked_at    timestamptz,
	changed_at    timestamptz,
	failures      int not null default 0,
	error         text not null default '',
	skipped       text[] not null default '{}',    -- 转不了的接口和原因
	auth          text[] not null default '{}',    -- 接口文档里写的认证方式
	created_by    text not null,
	created_at    timestamptz not null default now()
);
create index on sources (next_check_at);

create table tools (
	id         bigint generated always as identity primary key,
	source_id  bigint not null references sources on delete cascade,
	key        text not null,                      -- 在接口文档里的固定标识
	name       text not null,                      -- 第一次导入时定下来，以后不变
	live_id    bigint,                             -- 通过审核、正在用的版本
	removed_at timestamptz,                        -- 接口文档里已经没有它了
	created_at timestamptz not null default now(),
	unique (source_id, key),
	unique (source_id, name)
);

-- 工具的每个版本。通过之后就不再改，要改就建新的。
create table revisions (
	id           bigint generated always as identity primary key,
	tool_id      bigint not null references tools on delete cascade,
	upstream     bytea not null,                   -- 接口文档里这个工具的摘要，用来判断变没变
	origin       text not null check (origin in ('import', 'edit')),
	source_text  text not null,                    -- 接口文档里原来的说明
	description  text not null,                    -- 给模型看的说明
	input_schema json not null,
	fields       text[] not null default '{}',
	write_guess  boolean not null,                 -- 网关猜的读写
	write        boolean not null,                 -- 人定的读写
	host         text not null,
	binding      json not null,
	status       text not null default 'pending' check (status in ('pending', 'approved', 'rejected', 'superseded')),
	findings     jsonb not null default '[]',      -- 安全检查的结果
	edits        int not null default 0,           -- 每改一次加一。通过时要对上，防止通过的不是看到的那份
	edited_by    text not null,
	created_at   timestamptz not null default now(),
	reviewed_by  text,
	reviewed_at  timestamptz,
	review_note  text not null default ''
);
create index on revisions (tool_id);
create unique index one_pending on revisions (tool_id) where status = 'pending';
alter table tools add foreign key (live_id) references revisions;

create table servers (
	id           bigint generated always as identity primary key,
	slug         text not null unique,
	title        text not null default '',
	instructions text not null default '',
	created_by   text not null,
	created_at   timestamptz not null default now()
);

create table server_tools (
	server_id    bigint not null references servers on delete cascade,
	tool_id      bigint not null references tools on delete cascade,
	alias        text not null default '',         -- 换个名字，空表示不换
	description  text not null default '',         -- 换个说明，空表示不换
	fixed        jsonb not null default '{}',
	confirm      text not null default '' check (confirm in ('', 'client', 'page')),
	projection   boolean not null default true,    -- 允许模型用 _fields 只取部分字段
	mask         jsonb,                            -- 空表示用默认的隐藏规则
	rate_per_min int not null default 0 check (rate_per_min >= 0),
	timeout_ms   int not null default 0 check (timeout_ms between 0 and 600000),
	primary key (server_id, tool_id)
);

-- 每次发布的完整内容，存进去就不再改。回滚就是把 current_release 指回去。
create table releases (
	id         bigint generated always as identity primary key,
	content    json not null,
	note       text not null default '',
	created_by text not null,
	created_at timestamptz not null default now()
);

create table current_release (
	one        boolean primary key default true check (one),
	id         bigint not null references releases,
	changed_by text not null,
	changed_at timestamptz not null default now()
);

-- 调用 ------------------------------------------------------------------

-- 要在网页上确认的操作。参数加密存放，只给本人看。
create table confirmations (
	id         text primary key,
	user_id    bigint not null references users on delete cascade,
	agent      text not null,
	server     text not null,
	tool       text not null,
	args       bytea not null,
	digest     bytea not null,
	status     text not null default 'pending' check (status in ('pending', 'approved', 'declined')),
	used       boolean not null default false,
	created_at timestamptz not null default now(),
	decided_at timestamptz,
	expires_at timestamptz not null
);
create index on confirmations (user_id, digest);

-- 已经用过的一次性编号。
create table once (
	id         text primary key,
	expires_at timestamptz not null
);

create table calls (
	id        bigint generated always as identity primary key,
	at        timestamptz not null,
	user_name text not null,
	agent     text not null,
	server    text not null,
	tool      text not null,
	write     boolean not null,
	outcome   text not null,
	detail    text not null default '',
	ms        int not null,
	release   text not null default '',
	trace     text not null default ''
);
create index on calls (at);
create index on calls (user_name, at);
create index on calls (server, tool, at);

-- 谁改了什么配置。
create table changes (
	id     bigint generated always as identity primary key,
	at     timestamptz not null default now(),
	actor  text not null,
	action text not null,
	target text not null,
	detail jsonb
);
create index on changes (at);
