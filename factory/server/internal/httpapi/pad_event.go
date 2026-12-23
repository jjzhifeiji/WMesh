package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"wmesh/factory/internal/service"
)

const maxPadEvents = 2000 // 一次最多收几条事件，示教器每批只传两百条

const (
	padStatsMaxDims    = 4 // 统计最多同时选几个维度
	padStatsMaxDetail  = 2 // 其中补充内容的键最多几个
	padFilterMaxDetail = 3 // 补充内容过滤最多几条

	padQueryDefaultSpan = 7 * 24 * time.Hour   // 不带起始时刻时往前看七天
	padQueryMaxSpan     = 366 * 24 * time.Hour // 查询窗最长跨度，够看一整年
)

var errTooManyEvents = errors.New("too many events") // 一批事件超过条数上限，回 400

// 事件查询参数不合规的原因，都回 400。
var (
	errPadQuery      = errors.New("invalid query")         // 查询串转义写坏或夹着裸分号
	errPadRepeated   = errors.New("repeated parameter")    // 只收一个值的参数给了多次
	errPadRange      = errors.New("invalid time range")    // 起点不早于终点，跨度太长或年份太偏
	errPadBy         = errors.New("invalid by")            // 时刻口径不认识
	errPadGroup      = errors.New("invalid group")         // 维度空、重复、不认识或太多
	errPadFilter     = errors.New("invalid filter")        // 过滤值里有库不收的字符
	errPadDetail     = errors.New("invalid detail filter") // 补充内容的键不合规、重复或太多
	errPadAppVersion = errors.New("invalid appVersion")    // 版本号不是整数
)

// padSingleParams 是两个查询接口只收一个值的参数；给多次说不清以哪个为准。
var padSingleParams = []string{
	"from", "to", "by", "tz", "group", "limit",
	"kind", "result", "reason", "appVersion", "clientId", "padId", "personId", "installId",
}

// mountPadEvent 挂示教器使用事件的接收和查询。
func (h *Handler) mountPadEvent(mux *http.ServeMux) {
	// 收下示教器登录同步后补传的事件。
	mux.HandleFunc("POST /v1/factories/{id}/pad/events", h.flushPadEvents)
	// 按维度汇总全厂事件，只给能看报表的人。
	mux.HandleFunc("GET /v1/factories/{id}/pad-event-stats", h.listPadEventStats)
	// 逐条看完整事件，权限和过滤同上。
	mux.HandleFunc("GET /v1/factories/{id}/pad-events", h.listPadEvents)
}

// 一批事件；每条先留原文，再各自解开。
type padEventsBody struct {
	SentAtMs int64             `json:"sentAtMs"` // 示教器发出时的墙钟毫秒，算时钟偏差用
	Events   []json.RawMessage `json:"events"`   // 每条事件的原文
}

// 一条事件的线上格式；多出来的字段略过。
type padEventReq struct {
	ID             string          `json:"id"`             // 事件身份
	InstallID      string          `json:"installId"`      // 安装标识
	Seq            int64           `json:"seq"`            // 安装内连续序号
	ProcSeq        int64           `json:"procSeq"`        // 安装内第几次进程启动
	PadID          string          `json:"padId"`          // 平板标识
	PersonID       string          `json:"personId"`       // 当时登录的人，可空
	ClientID       string          `json:"clientId"`       // 当时绑定的设备，可空
	FactoryID      string          `json:"factoryId"`      // 当时所在厂，可空
	AppVersion     int64           `json:"appVersion"`     // 当时 versionCode
	AppVersionName string          `json:"appVersionName"` // 当时 versionName
	Kind           string          `json:"kind"`           // 事件类型
	Result         string          `json:"result"`         // 结果
	Reason         string          `json:"reason"`         // 原因
	DurationMs     *int64          `json:"durationMs"`     // 耗时毫秒，可不带
	OccurredAtMs   int64           `json:"occurredAtMs"`   // 平板墙钟毫秒
	UpMs           *int64          `json:"upMs"`           // 开机以来毫秒，可不带
	Detail         json.RawMessage `json:"detail"`         // 补充内容，由业务规整
}

// 收下一批事件；回 200 就表示每条都有定论，示教器可以整批删掉。
func (h *Handler) flushPadEvents(w http.ResponseWriter, r *http.Request) {
	// 按厂打开服务，再收这一批。
	h.withFactory(w, r, func(svc *service.Service) {
		// 大正文先验令牌再读，匿名者灌不进内存；被拒照留审计。
		if _, err := svc.Stats.AuthorizePadEvents(r.Context(), bearer(r)); err != nil {
			// 正文读完扔掉，示教器才能收到干净的 401。
			discardBody(r, maxPadEventBody)
			// 把失败译成状态回给调用方，不写成功。
			writeErr(w, err)
			return
		}
		// 承接这一批，每条事件先不解开。
		var req padEventsBody
		// 多带的字段略过；整段不是合法 JSON 才拒绝。
		if err := decodeJSONLoose(r, &req, maxPadEventBody); err != nil {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 条数超限整批拒绝，一条都不收。
		if len(req.Events) > maxPadEvents {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, errTooManyEvents)
			return
		}
		// 先留出列表，条数和送来的一一对应。
		items := make([]service.PadEventIn, 0, len(req.Events))
		// 逐条各自解开，坏的那条只做标记。
		for _, raw := range req.Events {
			// 解不开也要占住位置，下标才对得上。
			items = append(items, parsePadEvent(raw))
		}
		// 校验并写库，结构坏的列进拒绝。
		out, err := svc.Stats.FlushPadEvents(r.Context(), bearer(r), req.SentAtMs, items)
		// 上一步没通过则停止，不把失败写成成功。
		if err != nil {
			// 把失败译成状态回给调用方，不写成功。
			writeErr(w, err)
			return
		}
		// 通过之后把结果回给调用方。
		writeJSON(w, http.StatusOK, out)
	})
}

// parsePadEvent 单独解开一条；不是对象或字段类型不对就标成坏的，能认出的身份仍带上。
func parsePadEvent(raw json.RawMessage) service.PadEventIn {
	// 承接这一条，解到一半出错时前后字段仍会填上。
	var row padEventReq
	// 类型不对会报错，但不影响其它条。
	err := json.Unmarshal(raw, &row)
	// 空值解码不报错，要另看是不是对象。
	object := bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{"))
	return service.PadEventIn{
		Malformed:      err != nil || !object,
		ID:             row.ID,
		InstallID:      row.InstallID,
		Seq:            row.Seq,
		ProcSeq:        row.ProcSeq,
		PadID:          row.PadID,
		PersonID:       row.PersonID,
		ClientID:       row.ClientID,
		FactoryID:      row.FactoryID,
		AppVersion:     row.AppVersion,
		AppVersionName: row.AppVersionName,
		Kind:           row.Kind,
		Result:         row.Result,
		Reason:         row.Reason,
		DurationMs:     row.DurationMs,
		OccurredAtMs:   row.OccurredAtMs,
		UpMs:           row.UpMs,
		Detail:         row.Detail,
	}
}

// 按维度统计全厂事件。
func (h *Handler) listPadEventStats(w http.ResponseWriter, r *http.Request) {
	// 按厂打开服务，再查统计。
	h.withFactory(w, r, func(svc *service.Service) {
		// 地址里的查询参数只解一次，写坏的不悄悄丢掉。
		q, err := parsePadEventQuery(r.URL.RawQuery)
		// 解析失败则拒绝，不用这个残缺的值继续。
		if err != nil {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 统计和明细共用同一套时间窗和过滤。
		filter, err := parsePadEventFilter(q, time.Now())
		// 解析失败则拒绝，不用这个残缺的值继续。
		if err != nil {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 读取切日时区，不带按本厂时区。
		loc, err := parseTZQuery(q.Get("tz"))
		// 解析失败则拒绝，不用这个残缺的值继续。
		if err != nil {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 读取维度，不带按类型和结果。
		group, err := parsePadEventGroup(q.Get("group"))
		// 解析失败则拒绝，不用这个残缺的值继续。
		if err != nil {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 按选定维度汇总，越权则拒绝。
		out, err := svc.Stats.ListPadEventStats(r.Context(), bearer(r), filter, group, loc)
		// 上一步没通过则停止，不把失败写成成功。
		if err != nil {
			// 把失败译成状态回给调用方，不写成功。
			writeErr(w, err)
			return
		}
		// 通过之后把结果回给调用方。
		writeJSON(w, http.StatusOK, out)
	})
}

// 逐条列出全厂事件，新的在前。
func (h *Handler) listPadEvents(w http.ResponseWriter, r *http.Request) {
	// 按厂打开服务，再查明细。
	h.withFactory(w, r, func(svc *service.Service) {
		// 地址里的查询参数只解一次，写坏的不悄悄丢掉。
		q, err := parsePadEventQuery(r.URL.RawQuery)
		// 解析失败则拒绝，不用这个残缺的值继续。
		if err != nil {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 统计和明细共用同一套时间窗和过滤。
		filter, err := parsePadEventFilter(q, time.Now())
		// 解析失败则拒绝，不用这个残缺的值继续。
		if err != nil {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 读取条数，空着按业务默认，上限由业务收住。
		limit, err := parseCountQuery(q.Get("limit"))
		// 解析失败则拒绝，不用这个残缺的值继续。
		if err != nil {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 按条件取明细，越权则拒绝。
		out, err := svc.Stats.ListPadEvents(r.Context(), bearer(r), filter, limit)
		// 上一步没通过则停止，不把失败写成成功。
		if err != nil {
			// 把失败译成状态回给调用方，不写成功。
			writeErr(w, err)
			return
		}
		// 通过之后把结果回给调用方。
		writeJSON(w, http.StatusOK, out)
	})
}

// parsePadEventQuery 严格解开查询串；有一处写坏或单值参数给了多次就整个拒绝，免得漏掉过滤还回成功。
func parsePadEventQuery(raw string) (url.Values, error) {
	// 标准取参会丢掉写坏的那几对，这里要拿到错误。
	q, err := url.ParseQuery(raw)
	// 转义写坏或夹着裸分号都算解不开。
	if err != nil {
		return nil, errPadQuery
	}
	// 逐个核对只收一个值的参数。
	for _, name := range padSingleParams {
		// 给了多次就拒绝，不替调用方挑一个。
		if len(q[name]) > 1 {
			return nil, errPadRepeated
		}
	}
	return q, nil
}

// parsePadEventFilter 读查询窗和过滤；缺的时刻按 now 往前补，过滤值空着表示不限制。
func parsePadEventFilter(q url.Values, now time.Time) (service.PadEventFilter, error) {
	// 先记下文字类过滤，后面再验。
	f := service.PadEventFilter{
		Kind: q.Get("kind"), Result: q.Get("result"), Reason: q.Get("reason"), PadID: q.Get("padId"),
		To: now,
	}
	// 读取结束时刻，空着就到现在。
	to, err := parseTimeQuery(q.Get("to"))
	// 解析失败则拒绝，不用这个残缺的值继续。
	if err != nil {
		return f, err
	}
	// 带了结束时刻才改。
	if to != nil {
		// 到这一刻为止，不含它。
		f.To = *to
	}
	// 读取起始时刻，空着按结束时刻往前推。
	from, err := parseTimeQuery(q.Get("from"))
	// 解析失败则拒绝，不用这个残缺的值继续。
	if err != nil {
		return f, err
	}
	// 默认看结束前七天。
	f.From = f.To.Add(-padQueryDefaultSpan)
	// 带了起始时刻才改。
	if from != nil {
		// 从这一刻起，含它。
		f.From = *from
	}
	// 推算出来的起点也要看，年份太偏回包写不出来。
	if !padYearOK(f.From) || !padYearOK(f.To) {
		return f, errPadRange
	}
	// 起点要早于终点，跨度也不能太长，免得扫全表。
	if !f.From.Before(f.To) || f.To.Sub(f.From) > padQueryMaxSpan {
		return f, errPadRange
	}
	// 看按哪个时刻切。
	switch q.Get("by") {
	// 不带就按平板时刻。
	case "", "occurred":
	// 平板钟不准时按厂端收到时刻。
	case "received":
		// 切窗、切日和排序都换成收到时刻。
		f.ByReceived = true
	// 别的写法不猜。
	default:
		return f, errPadBy
	}
	// 文字类过滤里不能有库不收的字符。
	for _, v := range []string{f.Kind, f.Result, f.Reason, f.PadID} {
		// 送进库会报错，在这里先挡下。
		if !storableText(v) {
			return f, errPadFilter
		}
	}
	// 带了版本才按它过滤。
	if raw := q.Get("appVersion"); raw != "" {
		// 版本号是整数。
		v, err := strconv.ParseInt(raw, 10, 64)
		// 不是整数则拒绝。
		if err != nil {
			return f, errPadAppVersion
		}
		// 零表示当时没报版本，也能单独查。
		f.AppVersion = &v
	}
	// 读取设备编号，非法则拒绝。
	if f.ClientID, err = parseOptUUIDQuery(q.Get("clientId")); err != nil {
		return f, err
	}
	// 读取人的编号，非法则拒绝。
	if f.PersonID, err = parseOptUUIDQuery(q.Get("personId")); err != nil {
		return f, err
	}
	// 读取安装标识，非法则拒绝。
	if f.InstallID, err = parseOptUUIDQuery(q.Get("installId")); err != nil {
		return f, err
	}
	// 读取补充内容过滤，非法则拒绝。
	f.Detail, err = parsePadDetailFilter(q)
	return f, err
}

// padYearOK 换成世界时后年份是否在一到九九九九之间；超出时回包编码会失败，只剩空正文。
func padYearOK(t time.Time) bool {
	// 带时差的写法换算后可能跨年，要先换再看。
	y := t.UTC().Year()
	return y >= 1 && y <= 9999
}

// parsePadDetailFilter 收 detail.键=值 的过滤；键不合规、同键给多次或条数太多都拒绝。
func parsePadDetailFilter(q url.Values) ([]service.PadDetailMatch, error) {
	// 准备承接各条过滤。
	var out []service.PadDetailMatch
	// 键名不固定，只能把参数过一遍。
	for name, values := range q {
		// 只看带前缀的，其余参数已在别处读过。
		key, ok := strings.CutPrefix(name, service.PadDetailPrefix)
		// 不是补充内容的参数就略过。
		if !ok {
			continue
		}
		// 键不合规或同键给了多个值，说不清要查什么。
		if !service.ValidPadDetailKey(key) || len(values) != 1 || !storableText(values[0]) {
			return nil, errPadDetail
		}
		// 值空着和其它过滤一样表示不限制。
		if values[0] == "" {
			continue
		}
		// 收下这一条。
		out = append(out, service.PadDetailMatch{Key: key, Value: values[0]})
	}
	// 太多则拒绝，不悄悄丢掉几条。
	if len(out) > padFilterMaxDetail {
		return nil, errPadDetail
	}
	return out, nil
}

// parsePadEventGroup 拆开维度并逐个验；空着按类型和结果。
func parsePadEventGroup(raw string) ([]string, error) {
	// 不带就看各类型各结果有多少。
	if raw == "" {
		return []string{"kind", "result"}, nil
	}
	// 多个维度用逗号隔开。
	group := strings.Split(raw, ",")
	// 维度太多，结果没法看。
	if len(group) > padStatsMaxDims {
		return nil, errPadGroup
	}
	// 数一数用了几个补充内容的键。
	details := 0
	// 逐个核对，空项也算不认识。
	for i, dim := range group {
		// 不认识或前面已经选过都拒绝。
		if !service.ValidPadEventDim(dim) || slices.Contains(group[:i], dim) {
			return nil, errPadGroup
		}
		// 补充内容的键单独限数。
		if strings.HasPrefix(dim, service.PadDetailPrefix) {
			// 又用了一个。
			details++
		}
	}
	// 补充内容的键太多则拒绝。
	if details > padStatsMaxDetail {
		return nil, errPadGroup
	}
	return group, nil
}

// storableText 库的文本参数收不收得下：要是合法编码，且没有 0x00。
func storableText(s string) bool {
	// 两样缺一，库都会报错成 500。
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}
