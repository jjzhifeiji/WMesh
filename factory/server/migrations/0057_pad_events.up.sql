-- 示教器使用事件：焊接作业、连臂状态、进程启停、同步摘要各记一条，登录同步后整批补传，按产生端身份幂等。
-- 只建新表；人、设备、厂都不设外键，离线攒下的旧事件不能因对象已删而收不进来。
-- 类型和结果不用库内检查约束，示教器以后加新类型时老厂端也照收。
-- +goose Up

CREATE TABLE pad_events (
    id UUID PRIMARY KEY, -- 示教器生成的事件身份，重传靠它去重
    factory_id UUID NOT NULL, -- 收下这条事件的工厂
    install_id UUID NOT NULL, -- 示教器这次安装的标识，清数据后会变
    seq BIGINT NOT NULL, -- 这次安装内的连续序号，断号说明丢过事件
    proc_seq BIGINT NOT NULL DEFAULT 0, -- 这次安装内第几次进程启动
    pad_id TEXT NOT NULL DEFAULT '', -- 平板标识，读不到为空串
    person_id UUID, -- 发生时登录的人；登录前的事件为空
    client_id UUID, -- 发生时绑定的设备；未对臂为空
    app_version BIGINT NOT NULL DEFAULT 0, -- 发生时示教器 versionCode
    app_version_name TEXT NOT NULL DEFAULT '', -- 发生时示教器 versionName
    kind TEXT NOT NULL, -- 事件类型，如 weld_job、arm_link、crash
    result TEXT NOT NULL DEFAULT '', -- 结果短码
    reason TEXT NOT NULL DEFAULT '', -- 原因短码或短文字
    duration_ms BIGINT, -- 耗时毫秒；没有耗时的事件为空
    detail JSONB, -- 各类型自己的补充内容；没带为空
    occurred_at TIMESTAMPTZ NOT NULL, -- 平板墙钟，可能不准，越界的已夹到边界
    up_ms BIGINT, -- 发生时平板开机以来的毫秒；没带为空
    clock_skew_ms BIGINT, -- 收到时厂端钟减平板钟；平板没报时刻为空
    created_at TIMESTAMPTZ NOT NULL DEFAULT now() -- 厂端首次收到的时间
);

CREATE INDEX pad_events_occurred ON pad_events (occurred_at);
CREATE INDEX pad_events_kind_occurred ON pad_events (kind, occurred_at);
CREATE INDEX pad_events_created ON pad_events (created_at);
CREATE INDEX pad_events_install_seq ON pad_events (install_id, seq);

COMMENT ON TABLE pad_events IS '示教器使用事件，按产生端身份幂等；只在厂内，不进 WAN';
COMMENT ON COLUMN pad_events.id IS '示教器生成的事件身份，重复上传以首次为准';
COMMENT ON COLUMN pad_events.factory_id IS '收下这条事件的工厂';
COMMENT ON COLUMN pad_events.install_id IS '示教器这次安装的标识，清数据后会变';
COMMENT ON COLUMN pad_events.seq IS '这次安装内的连续序号，从 1 起；断号说明丢过事件';
COMMENT ON COLUMN pad_events.proc_seq IS '这次安装内第几次进程启动，从 1 起';
COMMENT ON COLUMN pad_events.pad_id IS '平板标识；读不到为空串';
COMMENT ON COLUMN pad_events.person_id IS '发生时登录的人；没人登录为空，不核对名册';
COMMENT ON COLUMN pad_events.client_id IS '发生时本机绑定的设备；未对臂为空';
COMMENT ON COLUMN pad_events.app_version IS '发生时示教器 versionCode；0 表示没报';
COMMENT ON COLUMN pad_events.app_version_name IS '发生时示教器 versionName';
COMMENT ON COLUMN pad_events.kind IS '事件类型，小写下划线短码';
COMMENT ON COLUMN pad_events.result IS '结果短码；没有为空串';
COMMENT ON COLUMN pad_events.reason IS '原因短码或短文字；没有为空串';
COMMENT ON COLUMN pad_events.duration_ms IS '耗时毫秒；没有耗时的事件为空';
COMMENT ON COLUMN pad_events.detail IS '各类型自己的补充内容，JSON 对象；没带为空';
COMMENT ON COLUMN pad_events.occurred_at IS '发生时刻，取平板墙钟，可能不准；越界的夹到 2000 至 2100 年';
COMMENT ON COLUMN pad_events.up_ms IS '发生时平板开机以来的毫秒；没带为空';
COMMENT ON COLUMN pad_events.clock_skew_ms IS '收到这批时厂端钟减平板钟的毫秒；平板没报时刻为空';
COMMENT ON COLUMN pad_events.created_at IS '厂端首次收到的时间；平板钟不准时按它统计';
