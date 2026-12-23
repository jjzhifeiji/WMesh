// 示教器事件落库：整批写入、按身份去重，坏数据只剔出坏的那几条。
package store_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"wmesh/factory/internal/platform/id"
	"wmesh/factory/internal/platform/testpg"
	"wmesh/factory/internal/store"
)

// 组一条字段齐全的事件，序号由用例给。
func padEvent(seq int64) store.PadEvent {
	return store.PadEvent{
		ID: id.New(), InstallID: id.New(), Seq: seq, ProcSeq: 1, Kind: "arm_link", Result: "up",
		OccurredAt: time.Date(2026, 9, 18, 8, 0, 0, 0, time.UTC),
	}
}

// 多条语句的大批一次写进；同批重复和再次上传都不重复入库，也不改已存内容。
func TestMergePadEventsDedup(t *testing.T) {
	// 测试没有取消信号，用空白上下文即可。
	ctx := context.Background()
	// 单独起一套厂库，免得用例互相踩到。
	facDB, facID := testpg.Fresh(t)
	// 按这家厂的稳定身份打开库。
	s := store.Open(facDB, facID)
	// 空批直接成功，不碰库。
	if out, err := s.MergePadEvents(ctx, nil); err != nil || out.Stored != 0 {
		// 空批报错就停测。
		t.Fatalf("empty: %+v %v", out, err)
	}
	// 两百五十条，要分三条语句写。
	rows := make([]store.PadEvent, 0, 251)
	// 逐条造出不同身份的事件。
	for i := range 250 {
		// 序号从一起，和示教器一致。
		rows = append(rows, padEvent(int64(i+1)))
	}
	// 第一条带上补充内容，核对能原样读回。
	rows[0].Detail = []byte(`{"port": 8083}`)
	// 末尾再放一条和第一条同身份的，落在另一条语句里。
	again := padEvent(999)
	// 身份相同，序号不同，用来看谁留下。
	again.ID = rows[0].ID
	// 放在最后，应当被跳过。
	rows = append(rows, again)
	// 整批写入，同批重复的只留第一条。
	out, err := s.MergePadEvents(ctx, rows)
	// 条数不对或有写不进的就停测。
	if err != nil || out.Stored != 250 || len(out.Unstorable) != 0 {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("first: %+v %v", out, err)
	}
	// 同一批再传一遍，应当一条都不新写。
	out, err = s.MergePadEvents(ctx, rows)
	// 还有新写入说明去重失效。
	if err != nil || out.Stored != 0 || len(out.Unstorable) != 0 {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("again: %+v %v", out, err)
	}
	// 读回第一条，核对各列。
	var got store.PadEvent
	// 读不到就停测。
	if err := facDB.First(&got, "id = ?", rows[0].ID).Error; err != nil {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("read: %v", err)
	}
	// 留下的应是首次那条，工厂由本层补上。
	if got.Seq != 1 || got.FactoryID != facID || string(got.Detail) != `{"port": 8083}` || !got.OccurredAt.Equal(rows[0].OccurredAt) {
		// 被后来的盖住或列对不上就停测。
		t.Fatalf("row: %+v", got)
	}
	// 没带的可空列应落空值，不落零。
	if got.PersonID != nil || got.ClientID != nil || got.DurationMs != nil || got.UpMs != nil || got.ClockSkewMs != nil || got.CreatedAt.IsZero() {
		// 空和零混了，统计会算错。
		t.Fatalf("nullable: %+v", got)
	}
	// 再读没带补充内容的一条。
	var bare store.PadEvent
	// 读不到或补充内容不是空就停测。
	if err := facDB.First(&bare, "id = ?", rows[1].ID).Error; err != nil || bare.Detail != nil {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("bare: %s %v", bare.Detail, err)
	}
	// 入参不该被改动，调用方还要接着用。
	if rows[0].FactoryID == facID {
		// 改了调用方的数据就停测。
		t.Fatal("caller rows changed")
	}
}

// 一批里混进库不收的数据，退回逐条写：好的照收，坏的按下标列出。
func TestMergePadEventsBadData(t *testing.T) {
	// 测试没有取消信号，用空白上下文即可。
	ctx := context.Background()
	// 单独起一套厂库，免得用例互相踩到。
	facDB, facID := testpg.Fresh(t)
	// 按这家厂的稳定身份打开库。
	s := store.Open(facDB, facID)
	// 第二条的数字指数超大，库的数值放不下。
	huge := padEvent(2)
	// 直接交给库，绕过上层的规整。
	huge.Detail = []byte(`{"x":1e200000}`)
	// 第四条的原因夹着 0x00，文本列不收。
	nul := padEvent(4)
	// 直接交给库，绕过上层的清洗。
	nul.Reason = "坏\x00字"
	// 好坏交错排，看下标对不对。
	rows := []store.PadEvent{padEvent(1), huge, padEvent(3), nul, padEvent(5)}
	// 最后再加一条和第一条同身份的，逐条写时也该跳过。
	rows = append(rows, rows[0])
	// 整批会失败，应自动退回逐条写。
	out, err := s.MergePadEvents(ctx, rows)
	// 三条好的入库，两条坏的列出，重复的都不算。
	if err != nil || out.Stored != 3 || !slices.Equal(out.Unstorable, []int{1, 3}) {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("mixed: %+v %v", out, err)
	}
	// 数一数库里实际留下几条。
	var n int64
	// 库里条数和报的不一致就停测。
	if err := facDB.Model(&store.PadEvent{}).Count(&n).Error; err != nil || n != 3 {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("count: %d %v", n, err)
	}
}

// 坏数据落在第二条语句里：第一条语句写进的也要撤回再逐条写，条数不能算错。
func TestMergePadEventsBadDataLaterStatement(t *testing.T) {
	// 单独起一套厂库，免得用例互相踩到。
	facDB, facID := testpg.Fresh(t)
	// 按这家厂的稳定身份打开库。
	s := store.Open(facDB, facID)
	// 一百五十条，要分两条语句写。
	rows := make([]store.PadEvent, 0, 150)
	// 逐条造出不同身份的事件。
	for i := range 150 {
		// 序号从一起，和示教器一致。
		rows = append(rows, padEvent(int64(i+1)))
	}
	// 第二条语句中间放一条库的数值放不下的。
	rows[129].Detail = []byte(`{"x":1e200000}`)
	// 整批会失败，应撤回后退回逐条写。
	out, err := s.MergePadEvents(context.Background(), rows)
	// 第一条语句没撤回的话，新写入数会少算。
	if err != nil || out.Stored != 149 || !slices.Equal(out.Unstorable, []int{129}) {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("later statement: %+v %v", out, err)
	}
	// 数一数库里实际留下几条。
	var n int64
	// 库里条数和报的不一致就停测。
	if err := facDB.Model(&store.PadEvent{}).Count(&n).Error; err != nil || n != 149 {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("count: %d %v", n, err)
	}
}

// 不是数据问题的故障整批报错，不能算成坏数据，否则示教器会删掉没存下的事件。
func TestMergePadEventsOutage(t *testing.T) {
	// 单独起一套厂库，免得用例互相踩到。
	facDB, facID := testpg.Fresh(t)
	// 按这家厂的稳定身份打开库。
	s := store.Open(facDB, facID)
	// 准备一个马上取消的上下文，模拟请求断开。
	ctx, cancel := context.WithCancel(context.Background())
	// 还没写就断开。
	cancel()
	// 请求断开应整批报错。
	if out, err := s.MergePadEvents(ctx, []store.PadEvent{padEvent(1)}); err == nil {
		// 当成功交回就停测。
		t.Fatalf("canceled: %+v", out)
	}
	// 把表改名，模拟库结构临时不对。
	if err := facDB.Exec("ALTER TABLE pad_events RENAME TO pad_events_gone").Error; err != nil {
		// 改名失败就没法往下验。
		t.Fatal(err)
	}
	// 表不在应整批报错，不列进坏数据。
	if out, err := s.MergePadEvents(context.Background(), []store.PadEvent{padEvent(1)}); err == nil {
		// 当成功交回就停测。
		t.Fatalf("no table: %+v", out)
	}
}

// 查询用例的固定身份，排序和比对都看得清。
var (
	padInstA  = uuid.MustParse("11111111-1111-4111-8111-111111111111") // 第一次安装
	padInstB  = uuid.MustParse("22222222-2222-4222-8222-222222222222") // 第二次安装
	padClient = uuid.MustParse("33333333-3333-4333-8333-333333333333") // 绑定的设备
	padPerson = uuid.MustParse("44444444-4444-4444-8444-444444444444") // 登录的人
)

// 查询窗：九月十八日到二十一日，按平板时刻能看到四条。
func padWindow() store.PadEventFilter {
	return store.PadEventFilter{
		From: time.Date(2026, 9, 18, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 9, 21, 0, 0, 0, 0, time.UTC),
	}
}

// 灌五条事件：三条焊接、一条连臂，另有一条平板钟停在 2000 年。
func seedPadEvents(t *testing.T, s *store.Store) {
	// 标成辅助步骤，失败时行号指向真正的用例。
	t.Helper()
	// 耗时一千毫秒。
	short := int64(1000)
	// 耗时两千零一毫秒。
	long := int64(2001)
	// 零毫秒也算带了耗时。
	zero := int64(0)
	// 四条正常的都在这一刻收到。
	received := time.Date(2026, 9, 20, 0, 0, 0, 0, time.UTC)
	// 焊接事件共有的部分。
	weld := func(seq int64, at time.Time, detail string) store.PadEvent {
		return store.PadEvent{
			ID: id.New(), InstallID: padInstA, Seq: seq, PadID: "pad-1", ClientID: &padClient, PersonID: &padPerson,
			AppVersion: 100, AppVersionName: "6.2.0", Kind: "weld_job", Result: "completed",
			Detail: []byte(detail), OccurredAt: at, CreatedAt: received,
		}
	}
	// 世界时十八日，东八区也还是十八日。
	first := weld(1, time.Date(2026, 9, 18, 15, 30, 0, 0, time.UTC), `{"weldKind":"tbar","mode":"arc"}`)
	// 用的是老版本。
	first.AppVersion, first.AppVersionName, first.DurationMs = 93, "6.1.42", &short
	// 世界时十八日，东八区已是十九日。
	second := weld(2, time.Date(2026, 9, 18, 16, 30, 0, 0, time.UTC), `{"weldKind":"single","mode":"arc"}`)
	// 耗时取单数，平均时要整除。
	second.DurationMs = &long
	// 和上一条同一时刻，序号中间缺了三和四。
	third := weld(5, second.OccurredAt, `{"weldKind":"tbar","mode":"sim","ownProgram":true}`)
	// 这条失败了，没有耗时。
	third.Result, third.Reason = "failed", "fault"
	// 另一台平板的连臂事件，没人登录也没绑设备。
	link := store.PadEvent{
		ID: id.New(), InstallID: padInstB, Seq: 1, PadID: "pad-2", AppVersion: 93, AppVersionName: "6.1.42",
		Kind: "arm_link", Result: "up", DurationMs: &zero,
		OccurredAt: time.Date(2026, 9, 19, 1, 0, 0, 0, time.UTC), CreatedAt: received,
	}
	// 平板钟不对的一条，只有按收到时刻才看得到。
	skewed := link
	// 换个身份和序号。
	skewed.ID, skewed.Seq, skewed.Result = id.New(), 9, "down"
	// 平板时刻很早，收到时东八区已是二十一日。
	skewed.OccurredAt, skewed.CreatedAt = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 9, 20, 16, 30, 0, 0, time.UTC)
	// 五条一起写入。
	out, err := s.MergePadEvents(context.Background(), []store.PadEvent{first, second, third, link, skewed})
	// 没全写进就停测。
	if err != nil || out.Stored != 5 {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("seed: %+v %v", out, err)
	}
}

// 每个维度单独分组、多维组合、按收到时刻切，以及各项汇总数。
func TestPadEventStatsGroups(t *testing.T) {
	// 测试没有取消信号，用空白上下文即可。
	ctx := context.Background()
	// 单独起一套厂库，免得用例互相踩到。
	facDB, facID := testpg.Fresh(t)
	// 按这家厂的稳定身份打开库。
	s := store.Open(facDB, facID)
	// 灌入固定的五条。
	seedPadEvents(t, s)
	// 东八区，用来看切日对不对。
	cst, err := time.LoadLocation("Asia/Shanghai")
	// 时区加载不了就停测。
	if err != nil {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatal(err)
	}
	// 每种分组配上应得的各行，条数多的在前，同数按值升序。
	cases := []struct {
		group    []string       // 选的维度
		loc      *time.Location // 切日时区
		received bool           // 是否按收到时刻
		want     []string       // 应得的各行
	}{
		{[]string{"kind"}, cst, false, []string{"map[kind:weld_job]=3", "map[kind:arm_link]=1"}},
		{[]string{"result"}, cst, false, []string{"map[result:completed]=2", "map[result:failed]=1", "map[result:up]=1"}},
		{[]string{"reason"}, cst, false, []string{"map[reason:]=3", "map[reason:fault]=1"}},
		// 版本按数字排，九十三在一百前面。
		{[]string{"version"}, cst, false, []string{"map[appVersion:93 appVersionName:6.1.42]=2", "map[appVersion:100 appVersionName:6.2.0]=2"}},
		{[]string{"client"}, cst, false, []string{"map[clientId:" + padClient.String() + "]=3", "map[clientId:]=1"}},
		{[]string{"pad"}, cst, false, []string{"map[padId:pad-1]=3", "map[padId:pad-2]=1"}},
		{[]string{"person"}, cst, false, []string{"map[personId:" + padPerson.String() + "]=3", "map[personId:]=1"}},
		{[]string{"install"}, cst, false, []string{"map[installId:" + padInstA.String() + "]=3", "map[installId:" + padInstB.String() + "]=1"}},
		// 同一批事件，换时区后落在不同的日子。
		{[]string{"day"}, cst, false, []string{"map[day:2026-09-19]=3", "map[day:2026-09-18]=1"}},
		{[]string{"day"}, time.UTC, false, []string{"map[day:2026-09-18]=3", "map[day:2026-09-19]=1"}},
		{[]string{"detail.weldKind"}, cst, false, []string{"map[detail.weldKind:tbar]=2", "map[detail.weldKind:]=1", "map[detail.weldKind:single]=1"}},
		// 四个维度连同版本共五列，全放满。
		{[]string{"kind", "detail.mode", "detail.weldKind", "version"}, cst, false, []string{
			"map[appVersion:93 appVersionName:6.1.42 detail.mode: detail.weldKind: kind:arm_link]=1",
			"map[appVersion:100 appVersionName:6.2.0 detail.mode:arc detail.weldKind:single kind:weld_job]=1",
			"map[appVersion:93 appVersionName:6.1.42 detail.mode:arc detail.weldKind:tbar kind:weld_job]=1",
			"map[appVersion:100 appVersionName:6.2.0 detail.mode:sim detail.weldKind:tbar kind:weld_job]=1",
		}},
		// 按收到时刻，钟不对的那条也出现，日子也按收到时刻算。
		{[]string{"day", "kind"}, cst, true, []string{"map[day:2026-09-20 kind:weld_job]=3", "map[day:2026-09-20 kind:arm_link]=1", "map[day:2026-09-21 kind:arm_link]=1"}},
	}
	// 逐种分组查一遍。
	for _, c := range cases {
		// 查询窗相同，只换时刻口径。
		f := padWindow()
		// 按用例选时刻列。
		f.ByReceived = c.received
		// 按这一种维度汇总。
		rows, total, truncated, err := s.PadEventStats(ctx, f, c.group, c.loc)
		// 查询出错就停测。
		if err != nil {
			// 指出是哪一种分组。
			t.Fatalf("%v: %v", c.group, err)
		}
		// 各行写成文字好比对。
		var got []string
		// 各组条数之和应等于总数。
		var sum int64
		// 逐行收下。
		for _, r := range rows {
			// 打印时键有序，直接比文字即可。
			got = append(got, fmt.Sprintf("%v=%d", r.Dims, r.Count))
			// 累加条数。
			sum += r.Count
		}
		// 行、次序、总数或截断标记不对就停测。
		if !slices.Equal(got, c.want) || total != sum || truncated {
			// 指出是哪一种分组。
			t.Fatalf("%v: got %q total %d truncated %v", c.group, got, total, truncated)
		}
	}
	// 单看焊接这一组的汇总数。
	rows, _, _, err := s.PadEventStats(ctx, padWindow(), []string{"kind"}, cst)
	// 三条里两条带耗时；序号一到五只有三条，看得出缺口。
	if err != nil || rows[0].DurationCount != 2 || rows[0].DurationMsSum != 3001 || rows[0].SeqMin != 1 || rows[0].SeqMax != 5 {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("weld aggregates: %+v %v", rows, err)
	}
	// 零毫秒算带了耗时。
	if rows[1].DurationCount != 1 || rows[1].DurationMsSum != 0 {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("link aggregates: %+v", rows[1])
	}
	// 不认识的维度、键里夹语句、一个都不给，都要报错。
	for _, group := range [][]string{{"nope"}, {"detail.a' OR 1=1"}, {"detail."}, nil} {
		// 查出结果说明没拦住。
		if _, _, _, err := s.PadEventStats(ctx, padWindow(), group, cst); err == nil {
			// 指出是哪一种维度。
			t.Fatalf("%q accepted", group)
		}
	}
}

// 每种过滤各查一次，统计和明细的命中要一致；明细从新到旧，能看出截断。
func TestPadEventFiltersAndList(t *testing.T) {
	// 测试没有取消信号，用空白上下文即可。
	ctx := context.Background()
	// 单独起一套厂库，免得用例互相踩到。
	facDB, facID := testpg.Fresh(t)
	// 按这家厂的稳定身份打开库。
	s := store.Open(facDB, facID)
	// 灌入固定的五条。
	seedPadEvents(t, s)
	// 老版本的版本号。
	old := int64(93)
	// 每种过滤配上应命中的序号，按新到旧。
	cases := []struct {
		name string                      // 用例名
		set  func(*store.PadEventFilter) // 怎么设过滤
		want []int64                     // 应命中的序号
	}{
		// 不过滤时四条全在。
		{"none", func(*store.PadEventFilter) {}, []int64{1, 5, 2, 1}},
		// 按事件类型。
		{"kind", func(f *store.PadEventFilter) { f.Kind = "arm_link" }, []int64{1}},
		// 按结果。
		{"result", func(f *store.PadEventFilter) { f.Result = "completed" }, []int64{2, 1}},
		// 按原因。
		{"reason", func(f *store.PadEventFilter) { f.Reason = "fault" }, []int64{5}},
		// 按版本号，两个安装各一条。
		{"version", func(f *store.PadEventFilter) { f.AppVersion = &old }, []int64{1, 1}},
		// 按设备，没绑设备的不算。
		{"client", func(f *store.PadEventFilter) { f.ClientID = &padClient }, []int64{5, 2, 1}},
		// 按平板标识。
		{"pad", func(f *store.PadEventFilter) { f.PadID = "pad-2" }, []int64{1}},
		// 按人，没人登录的不算。
		{"person", func(f *store.PadEventFilter) { f.PersonID = &padPerson }, []int64{5, 2, 1}},
		// 按安装标识。
		{"install", func(f *store.PadEventFilter) { f.InstallID = &padInstA }, []int64{5, 2, 1}},
		// 真假值按文字比。
		{"detail bool", func(f *store.PadEventFilter) { f.Detail = []store.PadDetailMatch{{Key: "ownProgram", Value: "true"}} }, []int64{5}},
		// 两条补充内容过滤要同时满足。
		{"detail pair", func(f *store.PadEventFilter) {
			// 起弧的 T 排只有一条。
			f.Detail = []store.PadDetailMatch{{Key: "mode", Value: "arc"}, {Key: "weldKind", Value: "tbar"}}
		}, []int64{1}},
		// 值里夹语句只当普通文字。
		{"detail quote", func(f *store.PadEventFilter) {
			// 拼进语句的话会命中全部。
			f.Detail = []store.PadDetailMatch{{Key: "mode", Value: "x' OR '1'='1"}}
		}, nil},
		// 起点那条在内，终点那两条不在。
		{"bounds", func(f *store.PadEventFilter) {
			// 两头正好落在事件时刻上。
			f.From, f.To = time.Date(2026, 9, 18, 15, 30, 0, 0, time.UTC), time.Date(2026, 9, 18, 16, 30, 0, 0, time.UTC)
		}, []int64{1}},
		// 钟不对的那条收到得最晚，排最前。
		{"received", func(f *store.PadEventFilter) { f.ByReceived = true }, []int64{9, 5, 2, 1, 1}},
	}
	// 逐种过滤查一遍。
	for _, c := range cases {
		// 从同一个查询窗出发。
		f := padWindow()
		// 加上这一种过滤。
		c.set(&f)
		// 明细全部取出，条数正好不算截断。
		rows, truncated, err := s.ListPadEvents(ctx, f, max(len(c.want), 1))
		// 查询出错或误报截断就停测。
		if err != nil || truncated {
			// 指出是哪一种过滤。
			t.Fatalf("%s: truncated %v %v", c.name, truncated, err)
		}
		// 只比序号，次序也要对。
		var got []int64
		// 逐条收下序号。
		for _, r := range rows {
			// 时刻相同的按序号倒排。
			got = append(got, r.Seq)
		}
		// 命中或次序不对就停测。
		if !slices.Equal(got, c.want) {
			// 指出是哪一种过滤。
			t.Fatalf("%s: got %v want %v", c.name, got, c.want)
		}
		// 同样的过滤做统计，总数应和明细一致。
		_, total, _, err := s.PadEventStats(ctx, f, []string{"day", "detail.mode"}, time.UTC)
		// 两边对不上就停测。
		if err != nil || total != int64(len(c.want)) {
			// 指出是哪一种过滤。
			t.Fatalf("%s: total %d %v", c.name, total, err)
		}
	}
	// 只取两条，应是最新的两条并标明后面还有。
	rows, truncated, err := s.ListPadEvents(ctx, padWindow(), 2)
	// 条数、次序或截断标记不对就停测。
	if err != nil || !truncated || len(rows) != 2 || rows[0].Kind != "arm_link" || rows[1].Seq != 5 {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("limit: %+v %v %v", rows, truncated, err)
	}
	// 各列都要读回，不能只有排序用到的。
	if r := rows[1]; r.InstallID != padInstA || r.ClientID == nil || *r.ClientID != padClient || r.DurationMs != nil || r.Reason != "fault" || len(r.Detail) == 0 || r.CreatedAt.IsZero() {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("columns: %+v", r)
	}
}

// 组数超过上限时截断，条数最多的留下，反复查次序不变，总数含被截掉的。
func TestPadEventStatsTruncated(t *testing.T) {
	// 测试没有取消信号，用空白上下文即可。
	ctx := context.Background()
	// 单独起一套厂库，免得用例互相踩到。
	facDB, facID := testpg.Fresh(t)
	// 按这家厂的稳定身份打开库。
	s := store.Open(facDB, facID)
	// 每条一个安装标识，正好比上限多一组。
	rows := make([]store.PadEvent, 0, store.PadStatsMaxRows+2)
	// 逐条造出不同安装的事件。
	for i := range store.PadStatsMaxRows + 1 {
		// 安装标识在夹具里随机生成。
		rows = append(rows, padEvent(int64(i+1)))
	}
	// 第一条换个类型，过滤掉它就正好满额。
	rows[0].Kind = "crash"
	// 最后一个安装再加一条，它应排最前。
	extra := padEvent(2000)
	// 归到最后那个安装名下。
	extra.InstallID = rows[store.PadStatsMaxRows].InstallID
	// 整批写入。
	if out, err := s.MergePadEvents(ctx, append(rows, extra)); err != nil || out.Stored != store.PadStatsMaxRows+2 {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("seed: %+v %v", out, err)
	}
	// 按安装分组，组数超限。
	first, total, truncated, err := s.PadEventStats(ctx, padWindow(), []string{"install"}, time.UTC)
	// 行数、总数或截断标记不对就停测。
	if err != nil || !truncated || len(first) != store.PadStatsMaxRows || total != store.PadStatsMaxRows+2 {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("truncated: rows %d total %d %v %v", len(first), total, truncated, err)
	}
	// 两条的那组排最前。
	if first[0].Count != 2 || first[0].Dims["installId"] != extra.InstallID.String() {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("head: %+v", first[0])
	}
	// 再查一遍，次序应一模一样。
	again, _, _, err := s.PadEventStats(ctx, padWindow(), []string{"install"}, time.UTC)
	// 次序会跳说明排序没定死。
	if err != nil || fmt.Sprint(again) != fmt.Sprint(first) {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("unstable order: %v", err)
	}
	// 滤掉换了类型的那条，组数正好等于上限。
	f := padWindow()
	// 只看连臂事件。
	f.Kind = "arm_link"
	// 正好满额不算截断。
	if full, _, truncated, err := s.PadEventStats(ctx, f, []string{"install"}, time.UTC); err != nil || truncated || len(full) != store.PadStatsMaxRows {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("full: %d %v %v", len(full), truncated, err)
	}
}
