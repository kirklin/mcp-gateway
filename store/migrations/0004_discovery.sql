-- 自动发现：到公司现有的系统里找服务，不用一个个手工添加。

create table discoveries (
	id             bigint generated always as identity primary key,
	name           text not null unique,
	kind           text not null,                   -- 去哪里找。register 表示不去找，由服务主动上报
	url            text not null default '',        -- 服务目录的地址
	namespaces     text[] not null default '{}',    -- Kubernetes：只看这些命名空间，空表示全部
	credential_id  bigint references credentials,   -- 读服务目录用的凭证
	secret         bytea,                           -- 上报令牌的摘要
	old_secret     bytea,                           -- 刚换掉的令牌，再留一天，让各个服务有时间换上新的
	old_until      timestamptz,
	owners         text[] not null default '{}',    -- 找到的服务由谁负责
	trust_owners   boolean not null default false,  -- 来源里写明了负责人的，以来源为准
	use_credential bigint references credentials,   -- 找到的服务用哪份凭证
	auto           boolean not null default false,  -- 找到后自动添加，不用人点
	grouped        boolean not null default false,  -- 添加服务时，顺便建一个同名的工具组
	every_minutes  int not null default 10 check (every_minutes > 0), -- 多久找一次；对于上报，是多久没上报算消失
	next_check_at  timestamptz not null default now(),
	checked_at     timestamptz,
	failures       int not null default 0,
	error          text not null default '',
	skipped        text[] not null default '{}',
	created_by     text not null,
	created_at     timestamptz not null default now()
);

create table found (
	id            bigint generated always as identity primary key,
	discovery_id  bigint not null references discoveries on delete cascade,
	key           text not null,                    -- 在来源里不变的编号
	name          text not null,
	description   text not null default '',
	protocol      text not null,
	url           text not null,
	options       jsonb not null default '{}',
	owners        text[] not null default '{}',     -- 来源里写的负责人
	state         text not null default 'new' check (state in ('new', 'added', 'ignored')),
	source_id     bigint references sources on delete set null,
	outdated      boolean not null default false,   -- 来源里的信息变了，已添加的服务还没跟着改
	failures      int not null default 0,
	error         text not null default '',         -- 上次没能添加的原因
	retry_at      timestamptz not null default now(),
	seen_at       timestamptz not null default now(),
	missing_since timestamptz,                      -- 从什么时候起，来源里没有它了
	created_at    timestamptz not null default now(),
	unique (discovery_id, key)
);
create index on found (source_id);

-- 跟着一个服务走的工具组：服务新增的工具自动放进来，审核通过后，下次发布就会生效。
alter table servers add follows bigint references sources on delete set null;
