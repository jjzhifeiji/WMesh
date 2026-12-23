// 示教器事件接收：逐条校验、夹取、清洗、去重和审计。
package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"wmesh/factory/internal/platform/audit"
	"wmesh/factory/internal/platform/domain"
	"wmesh/factory/internal/platform/id"
	"wmesh/factory/internal/platform/testpg"
	"wmesh/factory/internal/service"
	"wmesh/factory/internal/store"
)

// 事件用例的夹具：能直接读库的一座厂和超管会话。
type padFixture struct {
	db  *gorm.DB         // 本厂库，核对落库内容用
	fac *service.Service // 厂服务
	fid uuid.UUID        // 本厂身份
	tok string           // 超管会话
}

// 建一座厂并登录超管；库连接留给用例直接核对。
func newPadFixture(t *testing.T) padFixture {
	// 标成辅助步骤，失败时行号指向真正的用例。
	t.Helper()
	// 准备无取消的上下文，后面每次调用都挂在上面。
	ctx := context.Background()
	// 单独起一套厂库，免得用例互相踩到。
	db, fid := testpg.Fresh(t)
	// 按这家厂装上服务。
	fac := service.NewService(store.Open(db, fid))
	// 夹具不连 WAN，自签租约才能过厂况这道门。
	if err := fac.Store().GrantLocalLease(ctx); err != nil {
		// 租约签不出就停，后面都会被拒。
		t.Fatal(err)
	}
	// 写入首个超管，用默认口令。
	if _, err := fac.AcceptEnrollment(ctx, id.New(), "sa-pad", "超管", personPass("sa-pad")); err != nil {
		// 建超管失败就停，没有人可登录。
		t.Fatal(err)
	}
	// 登录换取会话令牌。
	tok, err := fac.Login(ctx, "sa-pad", personPass("sa-pad"))
	// 登录失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把登录的错误打出来并停住。
		t.Fatal(err)
	}
	return padFixture{db: db, fac: fac, fid: fid, tok: tok}
}

// 组一条合法事件，用例再改其中一项。
func (f padFixture) event() service.PadEventIn {
	return service.PadEventIn{
		ID: id.New().String(), InstallID: id.New().String(), Seq: 1, ProcSeq: 1, PadID: "pad-1",
		FactoryID: f.fid.String(), AppVersion: 93, AppVersionName: "6.1.42", Kind: "arm_link", Result: "up",
		OccurredAtMs: time.Date(2026, 9, 18, 8, 0, 0, 0, time.UTC).UnixMilli(),
	}
}

// 送一批并核对三数之和，返回结果。
func (f padFixture) flush(t *testing.T, items ...service.PadEventIn) service.PadEventFlushResult {
	// 标成辅助步骤，失败时行号指向真正的用例。
	t.Helper()
	// 用超管会话送这一批，不报平板时刻。
	out, err := f.fac.FlushPadEvents(context.Background(), f.tok, 0, items)
	// 送不进去就停，否则后面没有可靠结果。
	if err != nil {
		// 把错误打出来并停住。
		t.Fatal(err)
	}
	// 三个数之和必须等于条数，示教器靠它核对。
	if out.Stored+out.Duplicate+len(out.Rejected) != len(items) {
		// 对不上示教器会当成毒批。
		t.Fatalf("sum: %+v of %d", out, len(items))
	}
	return out
}

// 按身份读回落库的一条。
func (f padFixture) row(t *testing.T, eventID string) service.PadEvent {
	// 标成辅助步骤，失败时行号指向真正的用例。
	t.Helper()
	// 准备承接这一行。
	var row service.PadEvent
	// 没入库就停。
	if err := f.db.First(&row, "id = ?", eventID).Error; err != nil {
		// 把读库的错误打出来并停住。
		t.Fatalf("row %s: %v", eventID, err)
	}
	return row
}

// 取一个毫秒数的地址，组可空字段用。
func millis(v int64) *int64 { return &v }

// 每一种结构性错误都只拒它自己，给出各自的原因，同批好的照收。
func TestPadEventsReject(t *testing.T) {
	// 建厂并登录。
	f := newPadFixture(t)
	// 每种坏法配上应给的原因。
	cases := []struct {
		want string                    // 应给的拒绝原因
		mut  func(*service.PadEventIn) // 怎么改坏
	}{
		// 元素本身没解开。
		{"invalid event", func(e *service.PadEventIn) { e.Malformed = true }},
		// 身份空着。
		{"invalid id", func(e *service.PadEventIn) { e.ID = "" }},
		// 身份是全零。
		{"invalid id", func(e *service.PadEventIn) { e.ID = uuid.Nil.String() }},
		// 安装标识不是身份写法。
		{"invalid installId", func(e *service.PadEventIn) { e.InstallID = "x" }},
		// 安装标识是全零。
		{"invalid installId", func(e *service.PadEventIn) { e.InstallID = uuid.Nil.String() }},
		// 人的身份带了却不合法。
		{"invalid personId", func(e *service.PadEventIn) { e.PersonID = "x" }},
		// 设备身份带了却不合法。
		{"invalid clientId", func(e *service.PadEventIn) { e.ClientID = "x" }},
		// 工厂身份带了却不合法。
		{"invalid factoryId", func(e *service.PadEventIn) { e.FactoryID = "x" }},
		// 别厂的事件。
		{"factory does not match", func(e *service.PadEventIn) { e.FactoryID = id.New().String() }},
		// 序号为负。
		{"invalid seq", func(e *service.PadEventIn) { e.Seq = -1 }},
		// 进程启动次数为负。
		{"invalid procSeq", func(e *service.PadEventIn) { e.ProcSeq = -1 }},
		// 版本号为负。
		{"invalid appVersion", func(e *service.PadEventIn) { e.AppVersion = -1 }},
		// 类型空着。
		{"invalid kind", func(e *service.PadEventIn) { e.Kind = "" }},
		// 类型末尾带换行，整串匹配才挡得住。
		{"invalid kind", func(e *service.PadEventIn) { e.Kind = "crash\n" }},
		// 类型超过四十个字。
		{"invalid kind", func(e *service.PadEventIn) { e.Kind = strings.Repeat("a", 41) }},
		// 结果带大写。
		{"invalid result", func(e *service.PadEventIn) { e.Result = "Up" }},
		// 补充内容是数组。
		{"invalid detail", func(e *service.PadEventIn) { e.Detail = []byte(`[1]`) }},
		// 补充内容里有超大指数的数字。
		{"invalid detail", func(e *service.PadEventIn) { e.Detail = []byte(`{"x":1e200000}`) }},
		// 补充内容超过字节上限。
		{"detail too large", func(e *service.PadEventIn) { e.Detail = []byte(`{"x":"` + strings.Repeat("a", 8192) + `"}`) }},
	}
	// 坏的全放一批，前面垫一条好的。
	good := f.event()
	// 好的排第一，坏的下标从一起。
	items := []service.PadEventIn{good}
	// 逐种造出坏的一条。
	for _, c := range cases {
		// 先取一条合法的。
		bad := f.event()
		// 只改坏其中一项。
		c.mut(&bad)
		// 放进同一批。
		items = append(items, bad)
	}
	// 整批送，好的应收下。
	out := f.flush(t, items...)
	// 好的没收或坏的没全拒就停。
	if out.Stored != 1 || out.Duplicate != 0 || len(out.Rejected) != len(cases) {
		// 断言没通过就停，结果和预期不一致。
		t.Fatalf("batch: %+v", out)
	}
	// 逐条核对原因、下标和身份。
	for i, c := range cases {
		// 拒绝行按送来的顺序排。
		r := out.Rejected[i]
		// 原因或位置对不上就停。
		if r.Error != c.want || r.Index != i+1 || r.ID != items[i+1].ID {
			// 断言没通过就停，指出是哪一种坏法。
			t.Fatalf("case %d want %q got %+v", i, c.want, r)
		}
	}
	// 身份超长时只回传前六十四个字。
	long := f.event()
	// 造一个远超上限的身份。
	long.ID = strings.Repeat("长", 100)
	// 送进去看回传的长度。
	if got := f.flush(t, long).Rejected[0].ID; got != strings.Repeat("长", 64) {
		// 没截断会把垃圾整段回写。
		t.Fatalf("echo id: %q", got)
	}
}

// 时刻、耗时越界夹到边界照收，负的当没带。
func TestPadEventsClamp(t *testing.T) {
	// 建厂并登录。
	f := newPadFixture(t)
	// 钟停在 1970 年，耗时超长。
	early := f.event()
	// 时刻、耗时和开机时长一起改。
	early.OccurredAtMs, early.DurationMs, early.UpMs = 0, millis(1<<60), millis(123)
	// 钟跑到很远以后，耗时和开机时长为负。
	late := f.event()
	// 时刻、耗时和开机时长一起改。
	late.OccurredAtMs, late.DurationMs, late.UpMs = 1<<62, millis(-1), millis(-1)
	// 都在范围内的一条，应原样留下。
	plain := f.event()
	// 零毫秒是有效耗时，不能当没带。
	plain.DurationMs = millis(0)
	// 三条都应收下。
	if out := f.flush(t, early, late, plain); out.Stored != 3 {
		// 越界就拒会丢掉有效事件。
		t.Fatalf("clamp: %+v", out)
	}
	// 读回钟偏早的那条。
	got := f.row(t, early.ID)
	// 应夹到 2000 年初和 31 天，开机时长原样。
	if !got.OccurredAt.Equal(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)) || got.DurationMs == nil || *got.DurationMs != 31*24*3600*1000 || got.UpMs == nil || *got.UpMs != 123 {
		// 断言没通过就停。
		t.Fatalf("early: %+v", got)
	}
	// 读回钟偏晚的那条。
	got = f.row(t, late.ID)
	// 应夹到 2100 年前最后一毫秒，负数落空值。
	if !got.OccurredAt.Equal(time.Date(2099, 12, 31, 23, 59, 59, 999e6, time.UTC)) || got.DurationMs != nil || got.UpMs != nil {
		// 断言没通过就停。
		t.Fatalf("late: %+v", got)
	}
	// 读回正常的那条。
	got = f.row(t, plain.ID)
	// 时刻精确到毫秒，零耗时要留着。
	if got.OccurredAt.UnixMilli() != plain.OccurredAtMs || got.DurationMs == nil || *got.DurationMs != 0 {
		// 断言没通过就停。
		t.Fatalf("plain: %+v", got)
	}
}

// 文本去控制字符再截断；补充内容去掉 0x00、修好坏编码，字面写出来的转义原样保留。
func TestPadEventsClean(t *testing.T) {
	// 建厂并登录。
	f := newPadFixture(t)
	// 三个文本列都混进控制字符并超长。
	e := f.event()
	// 平板标识带 0x00。
	e.PadID = "\x00" + strings.Repeat("板", 90)
	// 版本名带换行。
	e.AppVersionName = "\n" + strings.Repeat("版", 50)
	// 原因带制表符和 0x00。
	e.Reason = "超\x00时\t" + strings.Repeat("因", 300)
	// 键和值都带 0x00，另有字面转义、坏编码、孤立代理和尖括号。
	e.Detail = []byte(`{"a\u0000b":"x\u0000y","list":[{"k":"\u0000"}],"lit":"\\u0000","bad":"` + "\xff" + `","sur":"\ud800","tag":"<b>","n":1766460000123}`)
	// 清洗后应收下。
	if out := f.flush(t, e); out.Stored != 1 {
		// 因脏字符拒收会丢掉崩溃现场。
		t.Fatalf("clean: %+v", out)
	}
	// 读回核对各列。
	got := f.row(t, e.ID)
	// 三列都应去干净并截到上限。
	if got.PadID != strings.Repeat("板", 80) || got.AppVersionName != strings.Repeat("版", 40) || got.Reason != "超时"+strings.Repeat("因", 198) {
		// 断言没通过就停。
		t.Fatalf("text: %+v", got)
	}
	// 准备承接补充内容。
	var detail map[string]any
	// 解不开就停。
	if err := json.Unmarshal(got.Detail, &detail); err != nil {
		// 把解码的错误打出来并停住。
		t.Fatal(err)
	}
	// 期望的规整结果，坏编码都成替换字符。
	want := map[string]any{"ab": "xy", "list": []any{map[string]any{"k": ""}}, "lit": `\u0000`, "bad": "\ufffd", "sur": "\ufffd", "tag": "<b>", "n": float64(1766460000123)}
	// 打印时键有序，直接比文字即可。
	if fmt.Sprint(detail) != fmt.Sprint(want) {
		// 断言没通过就停。
		t.Fatalf("detail: %v", detail)
	}
	// 人和设备带了合法身份就照记，不核对名册。
	who := f.event()
	// 两个身份都是本厂没有的。
	who.PersonID, who.ClientID = id.New().String(), id.New().String()
	// 发生时还没登录过厂，也应收下；空值当没带。
	who.FactoryID, who.Detail = "", []byte("null")
	// 送进去应收下。
	if out := f.flush(t, who); out.Stored != 1 {
		// 断言没通过就停。
		t.Fatalf("who: %+v", out)
	}
	// 读回核对身份和补充内容。
	got = f.row(t, who.ID)
	// 身份原样、工厂记本厂、补充内容为空。
	if got.PersonID == nil || got.PersonID.String() != who.PersonID || got.ClientID == nil || got.ClientID.String() != who.ClientID || got.FactoryID != f.fid || got.Detail != nil {
		// 断言没通过就停。
		t.Fatalf("who row: %+v", got)
	}
}

// 补充内容里极大的数字换成空值，极小的换成零，正常的原样；事件照收，读回不会胀大。
func TestPadEventsCleanNumbers(t *testing.T) {
	// 建厂并登录。
	f := newPadFixture(t)
	// 每种写法配上读回应得的内容。
	for _, c := range []struct{ raw, want string }{ // 送来的内容、读回的内容
		{`{"a":[1e308, -1e300, 1e-300, 12.5, 1797995673019]}`, `{"a": [null, null, 0, 12.5, 1797995673019]}`},
		// 卡在两头界线上的，正负都看，嵌套里也要处理。
		{`{"b":{"c":[1e18, -1e18, 900000000000000000, 1e-9, -9e-10, 0]}}`, `{"b": {"c": [null, null, 900000000000000000, 0.000000001, 0, 0]}}`},
	} {
		// 取一条合法事件。
		e := f.event()
		// 换上这一种补充内容。
		e.Detail = []byte(c.raw)
		// 这是清洗不是拒绝，应收下。
		if out := f.flush(t, e); out.Stored != 1 {
			// 指出是哪一种写法。
			t.Fatalf("%s: %+v", c.raw, out)
		}
		// 按库里读出的文字比，胀大了看得出来。
		if got := string(f.row(t, e.ID).Detail); got != c.want {
			// 断言没通过就停。
			t.Fatalf("%s: got %s", c.raw, got)
		}
	}
}

// 重复身份一律算已收，首次为准；库不收的列进拒绝并指回原下标。
func TestPadEventsDuplicateAndUnstorable(t *testing.T) {
	// 建厂并登录。
	f := newPadFixture(t)
	// 先收下一条。
	first := f.event()
	// 首次应入库。
	if out := f.flush(t, first); out.Stored != 1 || out.Rejected == nil {
		// 拒绝栏要是空列表，不能是空值。
		t.Fatalf("first: %+v", out)
	}
	// 同身份换内容，应算重复且不改已存的。
	again := first
	// 改掉原因，看库里会不会跟着变。
	again.Reason = "changed"
	// 同批里另有两条同身份的新事件。
	fresh := f.event()
	// 一条新的入库，其余两条算重复。
	if out := f.flush(t, again, fresh, fresh); out.Stored != 1 || out.Duplicate != 2 {
		// 断言没通过就停。
		t.Fatalf("dup: %+v", out)
	}
	// 已存内容不该被改。
	if got := f.row(t, first.ID); got.Reason != "" {
		// 首次为准被破坏就停。
		t.Fatalf("overwritten: %+v", got)
	}
	// 临时加一条约束，造出过了校验但库不收的数据。
	if err := f.db.Exec("ALTER TABLE pad_events ADD CONSTRAINT pad_events_probe CHECK (reason <> 'poison')").Error; err != nil {
		// 约束加不上就没法往下验。
		t.Fatal(err)
	}
	// 第一条身份坏，第三条库不收，其余正常。
	bad, poison := f.event(), f.event()
	// 身份改坏，过不了校验。
	bad.ID = "x"
	// 原因正好撞上临时约束。
	poison.Reason = "poison"
	// 四条一起送，下标要指回送来时的位置。
	out := f.flush(t, bad, f.event(), poison, f.event())
	// 两条好的入库，两条坏的各有原因。
	if out.Stored != 2 || len(out.Rejected) != 2 || out.Rejected[0].Index != 0 || out.Rejected[1] != (service.PadEventReject{Index: 2, ID: poison.ID, Error: "unstorable"}) {
		// 断言没通过就停。
		t.Fatalf("unstorable: %+v", out)
	}
}

// 时钟偏差、鉴权拒绝、断开的请求和两种审计。
func TestPadEventsAuthAndAudit(t *testing.T) {
	// 准备无取消的上下文，后面每次调用都挂在上面。
	ctx := context.Background()
	// 建厂并登录。
	f := newPadFixture(t)
	// 平板钟慢一小时的一批。
	e := f.event()
	// 平板发出时刻比厂端早一小时。
	sent := time.Now().Add(-time.Hour).UnixMilli()
	// 送进去应收下并算出偏差。
	if _, err := f.fac.FlushPadEvents(ctx, f.tok, sent, []service.PadEventIn{e}); err != nil {
		// 把错误打出来并停住。
		t.Fatal(err)
	}
	// 偏差应在一小时上下一分钟内。
	if got := f.row(t, e.ID); got.ClockSkewMs == nil || *got.ClockSkewMs < 3600_000 || *got.ClockSkewMs > 3660_000 {
		// 断言没通过就停。
		t.Fatalf("skew: %+v", got)
	}
	// 没报发出时刻的一批，偏差应为空。
	quiet := f.event()
	// 夹具默认不报时刻。
	f.flush(t, quiet)
	// 空着才对，记零会当成钟很准。
	if got := f.row(t, quiet.ID); got.ClockSkewMs != nil {
		// 断言没通过就停。
		t.Fatalf("no skew: %+v", got)
	}
	// 空批也算成功。
	f.flush(t)
	// 假令牌应按未登录拒绝。
	if _, err := f.fac.FlushPadEvents(ctx, "nope", 0, []service.PadEventIn{f.event()}); !errors.Is(err, domain.ErrUnauthorized) {
		// 放行说明门没关上。
		t.Fatalf("bad token: %v", err)
	}
	// 准备一个一开始就断开的请求。
	gone, cancel := context.WithCancel(ctx)
	// 调用之前就断开，走不到写库。
	cancel()
	// 鉴权查库时就被拦下，整批报错，不给定论。
	if out, err := f.fac.FlushPadEvents(gone, f.tok, 0, []service.PadEventIn{f.event()}); err == nil {
		// 断言没通过就停。
		t.Fatalf("canceled: %+v", out)
	}
	// 停用这座厂，之后的上报都该拒。
	if _, err := f.fac.ApplyLifecycle(ctx, service.FactoryDisabled, 1); err != nil {
		// 把转生命周期的错误打出来并停住。
		t.Fatal(err)
	}
	// 停用后应拒绝，事件留在示教器。
	if _, err := f.fac.FlushPadEvents(ctx, f.tok, 0, []service.PadEventIn{f.event()}); !errors.Is(err, domain.ErrFactoryDisabled) {
		// 放行说明停用没管住。
		t.Fatalf("disabled: %v", err)
	}
	// 读出审计，核对允许和拒绝各几条。
	rows, err := f.fac.ListAudit(ctx)
	// 读审计失败就停。
	if err != nil {
		// 把错误打出来并停住。
		t.Fatal(err)
	}
	// 按结果分别计数。
	counts := map[string]int{}
	// 只数上报事件这一动作。
	for _, row := range rows {
		// 对象固定是整批，允许的要带上是谁。
		if row.Action == "flush_pad_events" && row.Target == "batch" && (row.Result == audit.Deny || row.ActorID != nil) {
			// 这一种结果加一。
			counts[row.Result]++
		}
	}
	// 三次成功各一条，假令牌和停用各一条拒绝。
	if counts[audit.Allow] != 3 || counts[audit.Deny] < 2 {
		// 断言没通过就停。
		t.Fatalf("audit: %v", counts)
	}
}

// 事件查询只给能看全厂的人；成功、无权和库故障都留审计，汇总数和条数上限要对。
func TestPadEventQueries(t *testing.T) {
	// 准备无取消的上下文，后面每次调用都挂在上面。
	ctx := context.Background()
	// 建厂并登录超管。
	f := newPadFixture(t)
	// 一条带耗时和补充内容的焊接事件。
	weld := f.event()
	// 人和设备都带上，核对对外写法。
	weld.Kind, weld.Result, weld.DurationMs, weld.Detail = "weld_job", "completed", millis(5), []byte(`{"mode":"arc"}`)
	// 两个身份都是本厂没有的，也照样能查。
	weld.PersonID, weld.ClientID = id.New().String(), id.New().String()
	// 同类再来一条，耗时凑成除不尽的。
	other := weld
	// 换个身份，平均应向下取整。
	other.ID, other.DurationMs = id.New().String(), millis(6)
	// 五百零一条连臂事件，超过明细上限。
	items := []service.PadEventIn{weld, other}
	// 逐条补齐。
	for range 501 {
		// 都没有耗时。
		items = append(items, f.event())
	}
	// 整批收下，不报平板时刻，偏差应为空。
	if out := f.flush(t, items...); out.Stored != len(items) {
		// 断言没通过就停。
		t.Fatalf("seed: %+v", out)
	}
	// 查询窗罩住夹具的固定时刻。
	win := service.PadEventFilter{From: time.Date(2026, 9, 18, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 9, 19, 0, 0, 0, 0, time.UTC)}
	// 超管按类型和结果看统计。
	stats, err := f.fac.ListPadEventStats(ctx, f.tok, win, []string{"kind", "result"}, time.UTC)
	// 回带的条件、总数和行数不对就停。
	if err != nil || stats.By != "occurred" || stats.TZ != "UTC" || !stats.From.Equal(win.From) || !stats.To.Equal(win.To) || stats.Total != 503 || stats.Truncated || len(stats.Rows) != 2 {
		// 断言没通过就停。
		t.Fatalf("stats: %+v %v", stats, err)
	}
	// 没有耗时的一组，合计和平均都是零。
	if r := stats.Rows[0]; r.Count != 501 || r.DurationCount != 0 || r.DurationMsSum != 0 || r.DurationMsAvg != 0 {
		// 断言没通过就停。
		t.Fatalf("link row: %+v", r)
	}
	// 五加六再平均，整除得五。
	if r := stats.Rows[1]; r.Count != 2 || r.DurationMsSum != 11 || r.DurationMsAvg != 5 {
		// 断言没通过就停。
		t.Fatalf("weld row: %+v", r)
	}
	// 不带、超限和正常三种条数，各应回几条。
	for limit, want := range map[int]int{0: 100, 7: 7, 9999: 500} {
		// 都没取完，要标明后面还有。
		page, err := f.fac.ListPadEvents(ctx, f.tok, win, limit)
		// 条数或截断标记不对就停。
		if err != nil || len(page.Items) != want || !page.Truncated {
			// 指出是哪一种条数。
			t.Fatalf("limit %d: %d %v %v", limit, len(page.Items), page.Truncated, err)
		}
	}
	// 只看这条焊接事件的对外写法。
	win.Kind = "weld_job"
	// 两条正好取完。
	page, err := f.fac.ListPadEvents(ctx, f.tok, win, 2)
	// 没取全或误报截断就停。
	if err != nil || len(page.Items) != 2 || page.Truncated {
		// 断言没通过就停。
		t.Fatalf("weld page: %+v %v", page, err)
	}
	// 身份是文字，补充内容原样，没报的偏差空着。
	if r := page.Items[0]; r.PersonID != weld.PersonID || r.ClientID != weld.ClientID || string(r.Detail) != `{"mode": "arc"}` || r.DurationMs == nil || r.ClockSkewMs != nil {
		// 断言没通过就停。
		t.Fatalf("weld item: %+v", r)
	}
	// 再看没人登录、没带补充内容的一条。
	win.Kind = "arm_link"
	// 取一条即可。
	page, err = f.fac.ListPadEvents(ctx, f.tok, win, 1)
	// 空身份回空串，空补充内容回空对象。
	if err != nil || page.Items[0].PersonID != "" || page.Items[0].ClientID != "" || string(page.Items[0].Detail) != "{}" {
		// 断言没通过就停。
		t.Fatalf("link item: %+v %v", page, err)
	}

	// 两个查询用同一组入参，后面反复要用。
	both := func(tok string) (error, error) {
		// 先查统计。
		_, statsErr := f.fac.ListPadEventStats(ctx, tok, win, []string{"day"}, time.UTC)
		// 再查明细。
		_, listErr := f.fac.ListPadEvents(ctx, tok, win, 1)
		return statsErr, listErr
	}
	// 按角色建人并登录，交回会话。
	login := func(name, role string) string {
		// 超管建账号，默认口令立即可用。
		p, err := f.fac.CreatePerson(ctx, f.tok, name, name)
		// 建人失败就停。
		if err != nil {
			// 把错误打出来并停住。
			t.Fatal(err)
		}
		// 授上角色。
		if _, err := f.fac.GrantRole(ctx, f.tok, p.ID, role); err != nil {
			// 把错误打出来并停住。
			t.Fatal(err)
		}
		// 登录换取会话。
		return mustAdoptPassword(t, ctx, f.fac, name, personPass(name))
	}
	// 管理员能看全厂报表，事件也能看。
	if a, b := both(login("pad-admin", service.RoleOrgAdmin)); a != nil || b != nil {
		// 断言没通过就停。
		t.Fatalf("admin: %v %v", a, b)
	}
	// 操作员直接拒绝，不退成只看自己。
	if a, b := both(login("pad-op", service.RoleOperator)); !errors.Is(a, domain.ErrForbidden) || !errors.Is(b, domain.ErrForbidden) {
		// 断言没通过就停。
		t.Fatalf("operator: %v %v", a, b)
	}
	// 假令牌按未登录拒绝。
	if a, b := both("nope"); !errors.Is(a, domain.ErrUnauthorized) || !errors.Is(b, domain.ErrUnauthorized) {
		// 断言没通过就停。
		t.Fatalf("bad token: %v %v", a, b)
	}
	// 把表改名，模拟库故障。
	if err := f.db.Exec("ALTER TABLE pad_events RENAME TO pad_events_gone").Error; err != nil {
		// 改名失败就没法往下验。
		t.Fatal(err)
	}
	// 库故障要报错，不能当成没有事件。
	if a, b := both(f.tok); a == nil || b == nil {
		// 断言没通过就停。
		t.Fatalf("outage: %v %v", a, b)
	}
	// 读出审计，按动作、对象和结果计数。
	rows, err := f.fac.ListAudit(ctx)
	// 读审计失败就停。
	if err != nil {
		// 把错误打出来并停住。
		t.Fatal(err)
	}
	// 键是三项拼起来，带不带人也分开。
	counts := map[string]int{}
	// 逐行计数。
	for _, row := range rows {
		// 只有假令牌那次认不出人。
		counts[fmt.Sprint(row.Action, " ", row.Target, " ", row.Result, " ", row.ActorID != nil)]++
	}
	// 成功记看了什么，操作员和库故障各记一条带人的拒绝，假令牌记一条不带人的。
	for key, want := range map[string]int{
		// 统计成功时记的是维度串。
		"list_pad_event_stats kind,result " + audit.Allow + " true": 1,
		"list_pad_event_stats day " + audit.Allow + " true":         1,
		"list_pad_event_stats stats " + audit.Deny + " true":        2,
		"list_pad_event_stats stats " + audit.Deny + " false":       1,
		"list_pad_events events " + audit.Allow + " true":           6,
		"list_pad_events events " + audit.Deny + " true":            2,
		"list_pad_events events " + audit.Deny + " false":           1,
	} {
		// 多记少记都不对。
		if counts[key] != want {
			// 指出是哪一种审计。
			t.Fatalf("audit %q: %d want %d", key, counts[key], want)
		}
	}
}
