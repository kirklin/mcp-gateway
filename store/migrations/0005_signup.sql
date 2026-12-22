-- 自己注册的账号。审核通过之前一直是停用的，所有认停用状态的地方都不用再改。

alter table users
	add column pending boolean not null default false, -- 待审核
	add column note    text not null default '',       -- 注册时填的姓名和部门
	add constraint pending_is_disabled check (disabled or not pending);
