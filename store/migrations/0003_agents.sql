-- 登记过的智能体：身份核实过，可以替用户办事，也可以独立运行；在授权规则和记录里写成 @id。

create table agents (
	id            text primary key,                -- 名字，也是它的客户端编号
	title         text not null default '',
	owners        text[] not null default '{}',    -- 负责人，可以更换密钥
	secret        bytea,                           -- 密钥的摘要。空表示没有密钥
	old_secret    bytea,                           -- 刚换掉的密钥，再留一天，让它有时间换上新的
	old_until     timestamptz,
	issuer        text,                            -- 不用密钥时，靠运行环境签发的令牌证明身份：由谁签发
	subject       text,                            -- 以及令牌里的 sub
	audiences     text[] not null default '{}',    -- 它在公司登录系统和各个服务里的编号。写给这些编号的令牌，就是写给它的
	redirect_uris text[] not null default '{}',    -- 用户登录后跳回的地址
	disabled      boolean not null default false,
	used_at       timestamptz,
	created_by    text not null,
	created_at    timestamptz not null default now(),
	unique (issuer, subject)
);

-- 直接来调用的智能体之前，还经过了哪些。离用户近的在前。
alter table calls add via text[] not null default '{}';
alter table confirmations add via text[] not null default '{}';

-- @ 开头的写法从此只留给登记过的智能体。以前要是有人这样起名，先改掉，免得被当成登记过的。
update tokens set name = '(' || name || ')' where name like '@%';
update clients set name = '(' || name || ')' where name like '@%';
update users set name = 'user' || name where name like '@%';
