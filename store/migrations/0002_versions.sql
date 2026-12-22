-- 每个工具组自己发布、自己回退，不再一次发布全部工具组。

alter table servers add owners text[] not null default '{}'; -- 负责人，可以更改、发布和回退这个工具组

-- 工具多了以后，要能很快找到一个工具在哪些工具组里，以及它最近的版本
create index on server_tools (tool_id);
create index on revisions (tool_id, id);
drop index revisions_tool_id_idx;

-- 工具组发布过的每个版本，存进去就不再改。回退就是把 servers.live_id 指回去。
create table versions (
	id         bigint generated always as identity primary key,
	server_id  bigint not null references servers on delete cascade,
	number     int not null,                       -- 在这个工具组里是第几个版本
	content    json not null,
	key        text not null default '',           -- 发布时配置的摘要，之后对不上就说明又改过
	note       text not null default '',
	created_by text not null,
	created_at timestamptz not null default now(),
	unique (server_id, number)
);

alter table servers
	add live_id bigint references versions,        -- 线上的版本，空表示没有上线
	add live_by text,
	add live_at timestamptz;

-- 线上每变一次就加一条。最大的编号就是整个网关现在的版本，各个副本靠它判断要不要更新。
create table rollouts (
	id        bigint generated always as identity primary key,
	at        timestamptz not null default now(),
	server_id bigint references servers on delete set null,
	server    text not null,
	action    text not null check (action in ('publish', 'rollback', 'offline')),
	number    int,                                 -- 换成了第几个版本，下线时为空
	note      text not null default '',
	actor     text not null
);
create index on rollouts (server_id);

-- 把以前的整体发布拆开。内容没变的工具组不算新版本。
create temp table old on commit drop as
	select *, sum(fresh::int) over (partition by slug order by release) as number from (
		select r.id as release, r.note, r.created_by, r.created_at, v.value as content, v.value->>'slug' as slug,
			v.value::text is distinct from lag(v.value::text) over (partition by v.value->>'slug' order by r.id) as fresh
		from releases r, json_array_elements(r.content->'servers') v
	) items;

-- 配置里已经删掉、但还没发布所以仍在线上的工具组，补回来，升级不能让它突然下线。
insert into servers (slug, instructions, created_by)
	select o.slug, coalesce(o.content->>'instructions', ''), '系统' from old o join current_release c on c.id = o.release
	where not exists (select 1 from servers s where s.slug = o.slug);

insert into versions (server_id, number, content, note, created_by, created_at)
	select s.id, o.number, o.content, o.note, o.created_by, o.created_at from old o join servers s on s.slug = o.slug where o.fresh order by o.release, o.slug;

update servers s set live_id = v.id, live_by = c.changed_by, live_at = c.changed_at
	from current_release c join old o on o.release = c.id, versions v
	where s.slug = o.slug and v.server_id = s.id and v.number = o.number;

insert into rollouts (at, server_id, server, action, number, note, actor)
	select v.created_at, s.id, s.slug, 'publish', v.number, v.note, v.created_by from versions v join servers s on s.id = v.server_id order by v.id;
insert into rollouts (at, server_id, server, action, number, actor)
	select s.live_at, s.id, s.slug, 'rollback', v.number, s.live_by from servers s join versions v on v.id = s.live_id
	where v.number < (select max(number) from versions where server_id = s.id) order by s.slug;
insert into rollouts (at, server_id, server, action, actor)
	select c.changed_at, s.id, s.slug, 'offline', c.changed_by from servers s, current_release c
	where s.live_id is null and exists (select 1 from versions v where v.server_id = s.id) order by s.slug;

-- 调用记录里原来记的是整体发布的编号，换成工具组自己的。
alter table calls add version int;
update calls c set version = o.number from old o where c.release = o.release::text and c.server = o.slug;
alter table calls drop release;

drop table current_release, releases;
