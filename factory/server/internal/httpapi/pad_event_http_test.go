package httpapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"wmesh/factory/internal/httpapi"
	"wmesh/factory/internal/hub"
	"wmesh/factory/internal/platform/audit"
	"wmesh/factory/internal/platform/id"
	"wmesh/factory/internal/platform/testpg"
	"wmesh/factory/internal/service"
)

// 事件接收回包，字段名和示教器约定一致。
type padFlushBody struct {
	Stored    int                      `json:"stored"`    // 新入库条数
	Duplicate int                      `json:"duplicate"` // 重复条数
	Rejected  []service.PadEventReject `json:"rejected"`  // 永久拒绝的
}

// 拼一条合法事件的正文，extra 接在末尾，可放坏字段。
func padEventJSON(eventID, extra string) string {
	// 字段齐全，人、设备、厂都空着，像还没登录时那样。
	return `{"id":"` + eventID + `","installId":"` + id.New().String() + `","seq":7,"procSeq":2,"padId":"pad-1","personId":"","clientId":"","factoryId":"","appVersion":93,"appVersionName":"6.1.42","kind":"weld_job","result":"completed","reason":"","durationMs":1500,"occurredAtMs":1766460000123,"upMs":99,"detail":{"mode":"arc"}` + extra + `}`
}

// 验收事件接收的鉴权、宽松解码、逐条独立和各种状态码。
func TestPadEventsHTTP(t *testing.T) {
	// 连上测试库并建枢纽，连不上就停测。
	h, err := hub.New(testpg.AdminDSN())
	// 测试库连不上则停测。
	if err != nil {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("hub: %v", err)
	}
	// 为本测单独分配工厂，避免和别的库串。
	fid := id.New()
	// 测完删掉临时工厂并关掉枢纽。
	t.Cleanup(func() {
		// 删掉这个测试工厂，避免库一直留着。
		_ = h.Drop(fid)
		// 关掉枢纽，释放测试占用的连接。
		h.Close()
	})
	// 留下路由，超大正文要绕过网络直接调。
	router := httpapi.New(h, "").Router()
	// 拉起临时服务，测完由清理关掉。
	srv := httptest.NewServer(router)
	// 测完关闭临时服务，把端口让出来。
	t.Cleanup(srv.Close)
	// 按约定身份建厂，初始超管当场有效。
	svc, _ := enrollSA(t, h, fid)
	// 拼出本厂前缀。
	base := "/v1/factories/" + fid.String()
	// 登录网页并取回会话，失败则停测。
	tok := loginWeb(t, srv, base, "sa", "secret")
	// 这一测只打这一个地址。
	path := base + "/pad/events"

	// 匿名送两兆正文，应收到干净的 401，不是断线。
	code, body := do(t, srv, "POST", path, "", `{"events":["`+strings.Repeat("x", 2<<20)+`"]}`)
	// 不是未登录则本测失败。
	if code != http.StatusUnauthorized {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("anon %d %s", code, body)
	}
	// 被拒应留下正好一条拒绝审计。
	if n := auditDenies(t, svc, "flush_pad_events"); n != 1 {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("deny audits %d", n)
	}

	// 好坏混在一批，坏的不该拖累好的。
	good, typed := id.New().String(), id.New().String()
	// 依次是好的、字段类型错、数字、空值、身份非文字、重复的好的。
	events := []string{
		padEventJSON(good, `,"future":{"x":1}`),
		padEventJSON(typed, `,"seq":"seven"`),
		`42`, `null`, `{"id":5}`,
		padEventJSON(good, ""),
	}
	// 顶层也多带一个字段，应当略过。
	payload := `{"sentAtMs":1766460000123,"newField":true,"events":[` + strings.Join(events, ",") + `]}`
	// 送这一批，整批应给定论。
	code, body = do(t, srv, "POST", path, tok, payload)
	// 单条坏了就整批拒，则本测失败。
	if code != http.StatusOK {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("mixed %d %s", code, body)
	}
	// 接住回包。
	var out padFlushBody
	// 回包解不开则停测。
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("mixed body %s: %v", body, err)
	}
	// 新的一条、重复一条、坏的四条。
	if out.Stored != 1 || out.Duplicate != 1 || len(out.Rejected) != 4 {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("mixed out %+v", out)
	}
	// 解不开的那条仍能带回身份，取不到的回空串。
	for i, eventID := range []string{typed, "", "", ""} {
		// 坏的四条从第二个位置起连着排。
		want := service.PadEventReject{Index: i + 1, ID: eventID, Error: "invalid event"}
		// 位置、身份或原因不对则本测失败。
		if out.Rejected[i] != want {
			// 与预期不符就停测，避免后面连环误判。
			t.Fatalf("reject %d %+v", i, out.Rejected[i])
		}
	}

	// 空数组也算成功，拒绝栏回空列表。
	code, body = do(t, srv, "POST", path, tok, `{"events":[]}`)
	// 状态或正文不对则本测失败。
	if code != http.StatusOK || strings.TrimSpace(body) != `{"stored":0,"duplicate":0,"rejected":[]}` {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("empty %d %s", code, body)
	}
	// 正好两千条不算超。
	code, body = do(t, srv, "POST", path, tok, `{"events":[`+strings.Repeat("0,", 1999)+`0]}`)
	// 上限以内应当受理。
	if code != http.StatusOK {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("at limit %d %.200s", code, body)
	}
	// 多一条就整批拒绝。
	code, body = do(t, srv, "POST", path, tok, `{"events":[`+strings.Repeat("0,", 2000)+`0]}`)
	// 状态或原因不对则本测失败。
	if code != http.StatusBadRequest || !strings.Contains(body, "too many events") {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("over limit %d %s", code, body)
	}
	// 三种整段不合法的正文。
	for _, bad := range []string{`{"events":[`, `not json`, `{"events":{}}`} {
		// 整段解不开就没有逐条可言。
		code, body = do(t, srv, "POST", path, tok, bad)
		// 不是非法请求则本测失败。
		if code != http.StatusBadRequest {
			// 与预期不符就停测，避免后面连环误判。
			t.Fatalf("bad %q %d %s", bad, code, body)
		}
	}

	// 超过四兆的正文直接交给路由，不经网络免得断线干扰。
	req := httptest.NewRequest("POST", path, strings.NewReader(`{"events":["`+strings.Repeat("x", 4<<20)+`"]}`))
	// 带上会话令牌，先过鉴权。
	req.Header.Set("Authorization", "Bearer "+tok)
	// 录下回包。
	rec := httptest.NewRecorder()
	// 走和线上一样的路由。
	router.ServeHTTP(rec, req)
	// 不是正文过大则本测失败。
	if rec.Code != http.StatusRequestEntityTooLarge {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("too large %d %s", rec.Code, rec.Body.String())
	}

	// 停用这座厂后应回禁止。
	if _, err := svc.ApplyLifecycle(t.Context(), service.FactoryDisabled, 1); err != nil {
		// 停用失败就没法往下验。
		t.Fatal(err)
	}
	// 停用后再送一条。
	code, body = do(t, srv, "POST", path, tok, `{"events":[`+padEventJSON(id.New().String(), "")+`]}`)
	// 不是禁止则本测失败。
	if code != http.StatusForbidden {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("disabled %d %s", code, body)
	}
	// 读出审计，成功的每批一条。
	rows, err := svc.ListAudit(t.Context())
	// 读审计失败则停测。
	if err != nil {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatal(err)
	}
	// 从零起数允许的条数。
	allows := 0
	// 只数事件接收这一动作。
	for _, row := range rows {
		// 动作、对象和结果都对得上才算。
		if row.Action == "flush_pad_events" && row.Target == "batch" && row.Result == audit.Allow {
			// 又多一批成功。
			allows++
		}
	}
	// 混合批、空批和满额批各一条，被拒的请求不算。
	if allows != 3 {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("allow audits %d", allows)
	}
}

// 验收事件统计和明细的参数解析、缺省值、回包写法和状态码。
func TestPadEventQueriesHTTP(t *testing.T) {
	// 连上测试库并建枢纽，连不上就停测。
	h, err := hub.New(testpg.AdminDSN())
	// 测试库连不上则停测。
	if err != nil {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("hub: %v", err)
	}
	// 为本测单独分配工厂，避免和别的库串。
	fid := id.New()
	// 测完删掉临时工厂并关掉枢纽。
	t.Cleanup(func() {
		// 删掉这个测试工厂，避免库一直留着。
		_ = h.Drop(fid)
		// 关掉枢纽，释放测试占用的连接。
		h.Close()
	})
	// 拉起临时服务，测完由清理关掉。
	srv := httptest.NewServer(httpapi.New(h, "").Router())
	// 测完关闭临时服务，把端口让出来。
	t.Cleanup(srv.Close)
	// 按约定身份建厂，初始超管当场有效。
	svc, _ := enrollSA(t, h, fid)
	// 拼出本厂前缀。
	base := "/v1/factories/" + fid.String()
	// 登录网页并取回会话，失败则停测。
	tok := loginWeb(t, srv, base, "sa", "secret")
	// 一条平板时刻在 2025 年，一条就在刚才。
	oldID, nowID := id.New().String(), id.New().String()
	// 刚才那条的原因、设备、人和安装各给一个值，过滤时用。
	reason, client, person, install := "fault", id.New().String(), id.New().String(), id.New().String()
	// 补充内容里放上地址里要转义的字符。
	recent, _ := json.Marshal(map[string]any{"mode": "sim", "note": "a+b&c"})
	// 拼上刚才的毫秒时刻。
	nowMs, _ := json.Marshal(time.Now().Add(-time.Minute).UnixMilli())
	// 后写的同名字段生效，把夹具里的值盖掉。
	extra := `,"seq":8,"reason":"` + reason + `","clientId":"` + client + `","personId":"` + person + `","installId":"` + install + `","occurredAtMs":` + string(nowMs) + `,"detail":` + string(recent)
	// 两条一起送。
	payload := `{"events":[` + padEventJSON(oldID, "") + `,` + padEventJSON(nowID, extra) + `]}`
	// 都应收下。
	if code, body := do(t, srv, "POST", base+"/pad/events", tok, payload); code != http.StatusOK || gjson(t, body, "stored") != "2" {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("seed %d %s", code, body)
	}
	// 查统计并解开，状态不对就停测。
	stats := func(query string) service.PadEventStats {
		// 带着会话查。
		code, body := do(t, srv, "GET", base+"/pad-event-stats"+query, tok, "")
		// 准备承接回包。
		var out service.PadEventStats
		// 不成功或解不开都停测。
		if err := json.Unmarshal([]byte(body), &out); code != http.StatusOK || err != nil {
			// 与预期不符就停测，避免后面连环误判。
			t.Fatalf("stats %s %d %s", query, code, body)
		}
		return out
	}
	// 什么都不带：近七天、平板时刻、厂时区、按类型和结果。
	out := stats("")
	// 缺省值不对就停测。
	if out.To.Sub(out.From) != 7*24*time.Hour || time.Since(out.To) > time.Minute || out.By != "occurred" || out.TZ == "" || strings.Join(out.Group, ",") != "kind,result" {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("defaults %+v", out)
	}
	// 七天内只有刚才那条。
	if out.Total != 1 || len(out.Rows) != 1 || out.Rows[0].Dims["kind"] != "weld_job" || out.Rows[0].Dims["result"] != "completed" || out.Rows[0].SeqMin != 8 {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("default rows %+v", out)
	}
	// 按收到时刻两条都在，时区和维度原样带回。
	out = stats("?by=received&tz=America/Los_Angeles&group=version,detail.mode")
	// 条件没传到底就停测。
	if out.By != "received" || out.TZ != "America/Los_Angeles" || out.Total != 2 || len(out.Rows) != 2 || out.Rows[0].Dims["appVersion"] != "93" || out.Rows[1].Dims["detail.mode"] != "sim" {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("received %+v", out)
	}
	// 只给结束时刻，起点应是它之前七天，罩住 2025 年那条。
	if out = stats("?to=2025-12-24T00:00:00Z&group=day&tz=UTC"); out.Total != 1 || out.Rows[0].Dims["day"] != "2025-12-23" || !out.From.Equal(time.Date(2025, 12, 17, 0, 0, 0, 0, time.UTC)) {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("to only %+v", out)
	}
	// 没有命中时行是空列表，不是空值。
	if code, body := do(t, srv, "GET", base+"/pad-event-stats?kind=crash", tok, ""); code != http.StatusOK || !strings.Contains(body, `"rows":[],"total":0,"truncated":false`) {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("no rows %d %s", code, body)
	}
	// 每种过滤各给一个命中的值和一个不命中的值。
	for _, c := range []struct{ name, hit, miss string }{ // 参数名、命中的值、不命中的值
		{"kind", "weld_job", "crash"}, {"result", "completed", "failed"}, {"appVersion", "93", "94"}, {"padId", "pad-1", "pad-9"},
		{"detail.mode", "sim", "arc"}, {"detail.note", "a+b&c", "a b"},
		{"reason", reason, "other"}, {"clientId", client, person}, {"personId", person, client}, {"installId", install, client},
	} {
		// 命中的应有一条。
		if got := stats("?" + url.Values{c.name: {c.hit}}.Encode()); got.Total != 1 {
			// 指出是哪一个参数。
			t.Fatalf("filter %s hit %+v", c.name, got)
		}
		// 不命中的应一条都没有。
		if got := stats("?" + url.Values{c.name: {c.miss}}.Encode()); got.Total != 0 {
			// 指出是哪一个参数。
			t.Fatalf("filter %s miss %+v", c.name, got)
		}
	}

	// 明细按收到时刻都能看到，收到时刻相同的按序号倒排。
	code, body := do(t, srv, "GET", base+"/pad-events?by=received", tok, "")
	// 准备承接明细。
	var page service.PadEventPage
	// 条数、次序或截断标记不对就停测。
	if err := json.Unmarshal([]byte(body), &page); code != http.StatusOK || err != nil || len(page.Items) != 2 || page.Items[0].ID.String() != nowID || page.Items[1].ID.String() != oldID || page.Truncated {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("list %d %s", code, body)
	}
	// 时刻带毫秒，空身份回空串，没有的数值不带。
	if !strings.Contains(body, `"occurredAt":"2025-12-23T03:20:00.123Z"`) || !strings.Contains(body, `"personId":""`) || strings.Contains(body, "clockSkewMs") || !strings.Contains(body, `"detail":{"mode":"arc"}`) {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("list shape %s", body)
	}
	// 只取一条，应标明后面还有。
	code, body = do(t, srv, "GET", base+"/pad-events?by=received&limit=1", tok, "")
	// 状态或截断标记不对就停测。
	if code != http.StatusOK || !strings.Contains(body, `"truncated":true`) {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("list limit %d %s", code, body)
	}

	// 两个接口共用的坏参数。
	shared := []string{
		"from=x", "to=x", "from=2026-09-19T00:00:00Z&to=2026-09-19T00:00:00Z", "from=2026-09-20T00:00:00Z&to=2026-09-19T00:00:00Z",
		"from=2025-01-01T00:00:00Z&to=2026-01-02T00:00:01Z", "by=created", "appVersion=x", "clientId=x", "personId=x", "installId=x",
		"kind=%00", "padId=%ff", "detail.mode=%00", "detail.a-b=1", "detail.=1", "detail.1a=1", "detail.a.b=1",
		"detail.mode=a&detail.mode=b", "detail.a=1&detail.b=1&detail.c=1&detail.d=1",
	}
	// 转义写坏或夹着裸分号的，不能当没过滤。
	shared = append(shared, "kind=%zz", "kind=weld_job&%zz=1", "kind=crash;result=up", "detail.mode=%2")
	// 换成世界时后年份太偏的，包括只给终点时推算出来的起点。
	shared = append(shared,
		"to=0000-01-03T00:00:00Z", "to=0001-01-03T00:00:00Z", "from=0001-01-01T00:00:00%2B08:00&to=0001-01-02T00:00:00Z",
		"from=9999-12-31T00:00:00Z&to=9999-12-31T23:00:00-05:00", "from=9999-12-31T22:00:00-05:00&to=9999-12-31T23:00:00-05:00",
	)
	// 只收一个值的参数各给两次，值本身都合法。
	for _, q := range []string{
		// 时间窗、口径、时区、维度和条数。
		"from=2026-09-18T00:00:00Z", "to=2026-09-19T00:00:00Z", "by=received", "tz=UTC", "group=kind", "limit=1",
		// 文字和版本过滤。
		"kind=crash", "result=up", "reason=fault", "appVersion=93", "padId=pad-1",
		// 三种身份过滤。
		"clientId=" + client, "personId=" + person, "installId=" + install,
	} {
		// 两次给一样的值也说不清，照样拒绝。
		shared = append(shared, q+"&"+q)
	}
	// 坏参数按接口分开放。
	bad := map[string][]string{
		"/pad-event-stats": append([]string{
			"tz=Bad/Zone", "tz=Local", "group=nope", "group=kind,", "group=,", "group=kind,kind", "group=kind,result,reason,day,pad",
			"group=detail.a,detail.b,detail.c", "group=detail.", "group=detail.a-b", "group=detail.a,detail.a",
		}, shared...),
		"/pad-events": append([]string{"limit=-1", "limit=x"}, shared...),
	}
	// 逐个接口、逐个参数试。
	for path, queries := range bad {
		// 每次只坏一处。
		for _, q := range queries {
			// 不是非法请求则本测失败。
			if code, body := do(t, srv, "GET", base+path+"?"+q, tok, ""); code != http.StatusBadRequest {
				// 指出是哪个接口哪个参数。
				t.Fatalf("bad %s?%s %d %s", path, q, code, body)
			}
		}
		// 参数错误不留拒绝审计。
		if n := auditDenies(t, svc, map[string]string{"/pad-event-stats": "list_pad_event_stats", "/pad-events": "list_pad_events"}[path]); n != 0 {
			// 与预期不符就停测，避免后面连环误判。
			t.Fatalf("bad %s denies %d", path, n)
		}
	}
	// 年份正好在两头界线内的应受理，正文也要写得出来。
	for _, q := range []string{"?to=0001-01-08T00:00:00Z", "?to=9999-12-31T23:59:59Z"} {
		// 正文空着会解不开，当场停测。
		if got := stats(q); got.Total != 0 {
			// 指出是哪一头。
			t.Fatalf("edge year %s %+v", q, got)
		}
	}
	// 卡在上限的写法都该受理：整一年、四个维度含两个键、三条补充内容过滤。
	stats("?from=2025-01-01T00:00:00Z&to=2026-01-02T00:00:00Z&group=kind,version,detail.a,detail.b&detail.a=1&detail.b=1&detail.c=1")

	// 建一名操作员，他看不了全厂事件。
	op, err := svc.CreatePerson(t.Context(), tok, "op-a", "焊工A")
	// 这一步失败则停测，避免在坏结果上继续。
	if err != nil {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatal(err)
	}
	// 授权失败则停测，后面的身份就不对。
	if _, err := svc.GrantRole(t.Context(), tok, op.ID, service.RoleOperator); err != nil {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatal(err)
	}
	// 登录取会话。
	opTok := loginWeb(t, srv, base, "op-a", defaultPass("op-a"))
	// 两个接口都试一遍。
	for _, path := range []string{"/pad-event-stats", "/pad-events"} {
		// 操作员应回禁止，不是只看自己的。
		if code, body := do(t, srv, "GET", base+path, opTok, ""); code != http.StatusForbidden {
			// 指出是哪个接口。
			t.Fatalf("op %s %d %s", path, code, body)
		}
		// 没登录应回未登录。
		if code, body := do(t, srv, "GET", base+path, "", ""); code != http.StatusUnauthorized {
			// 指出是哪个接口。
			t.Fatalf("anon %s %d %s", path, code, body)
		}
	}
}
