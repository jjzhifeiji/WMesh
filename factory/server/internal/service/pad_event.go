package service

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"wmesh/factory/internal/platform/audit"
	"wmesh/factory/internal/store"
)

const (
	padEventMaxPadID       = 80   // 平板标识最多留几个字
	padEventMaxVersionName = 40   // 版本名最多留几个字
	padEventMaxReason      = 200  // 原因最多留几个字
	padEventMaxDetail      = 8192 // 补充内容规整后的字节上限
	padEventMaxEchoID      = 64   // 拒绝行里回传身份的字数上限

	padDetailMaxNumber = 1e18 // 补充内容里数字的绝对值到这个数就换成空值
	padDetailMinNumber = 1e-9 // 非零数字的绝对值比它还小就换成零

	padEventMaxDurationMs = int64(31 * 24 * time.Hour / time.Millisecond) // 耗时上限 31 天，超了按上限记
)

// padEventMinAt 平板时刻的下限，更早的按它记；没校过的钟会停在 1970 年。
var padEventMinAt = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()

// padEventMaxAt 平板时刻的上限，即 2100 年前最后一毫秒，更晚的按它记。
var padEventMaxAt = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli() - 1

var padEventKindRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`) // 事件类型短码的写法

var padEventResultRe = regexp.MustCompile(`^[a-z0-9_]{0,40}$`) // 结果短码的写法，可空

// 单条永久拒绝的原因；示教器收到后不再重传，只用来排查。
const (
	padRejectEvent      = "invalid event"          // 不是对象，或字段类型不对
	padRejectID         = "invalid id"             // 事件身份不合法
	padRejectInstallID  = "invalid installId"      // 安装标识不合法
	padRejectPersonID   = "invalid personId"       // 人的身份不合法
	padRejectClientID   = "invalid clientId"       // 设备身份不合法
	padRejectFactoryID  = "invalid factoryId"      // 工厂身份不合法
	padRejectFactory    = "factory does not match" // 事件属于别的厂
	padRejectSeq        = "invalid seq"            // 序号为负
	padRejectProcSeq    = "invalid procSeq"        // 进程启动次数为负
	padRejectAppVersion = "invalid appVersion"     // 版本号为负
	padRejectKind       = "invalid kind"           // 类型短码写法不对
	padRejectResult     = "invalid result"         // 结果短码写法不对
	padRejectDetail     = "invalid detail"         // 补充内容不是对象或解不开
	padRejectDetailSize = "detail too large"       // 补充内容超过字节上限
	padRejectUnstorable = "unstorable"             // 过了校验但库不收
)

// PadEventIn 是一条待校验的事件，文本身份还没解析。
type PadEventIn struct {
	Malformed      bool   // 这个元素没能解成事件，直接拒绝
	ID             string // 事件身份
	InstallID      string // 安装标识
	Seq            int64  // 安装内连续序号
	ProcSeq        int64  // 安装内第几次进程启动
	PadID          string // 平板标识
	PersonID       string // 当时登录的人；没人为空串
	ClientID       string // 当时绑定的设备；没绑为空串
	FactoryID      string // 发生时所在厂；从未登录过为空串
	AppVersion     int64  // 当时 versionCode
	AppVersionName string // 当时 versionName
	Kind           string // 事件类型
	Result         string // 结果
	Reason         string // 原因
	DurationMs     *int64 // 耗时毫秒；没带为空
	OccurredAtMs   int64  // 平板墙钟毫秒
	UpMs           *int64 // 开机以来毫秒；没带为空
	Detail         []byte // 补充内容原文；没带为空
}

// PadEventFlushResult 是一批事件的定论；三个数加起来正好是送来的条数。
type PadEventFlushResult struct {
	Stored    int              `json:"stored"`    // 这次新入库的条数
	Duplicate int              `json:"duplicate"` // 以前收过或同批重复的条数
	Rejected  []PadEventReject `json:"rejected"`  // 永久拒绝的，示教器不必再传
}

// PadEventReject 是一条被永久拒绝的事件。
type PadEventReject struct {
	Index int    `json:"index"` // 在这批里的下标，从零起，以它为准
	ID    string `json:"id"`    // 送来的身份原文；取不到为空串
	Error string `json:"error"` // 英文原因
}

// AuthorizePadEvents 收事件前先核会话，和焊次补传同一道门；不通过就留拒绝审计。
// HTTP 读大正文前先调它，匿名者灌不进内存。
func (s *Stats) AuthorizePadEvents(ctx context.Context, token string) (Account, error) {
	// 先确认会话仍有效且还握着角色
	acc, err := s.requirePadActor(ctx, token)
	// 会话无效或账号已停用，拒绝继续
	if err != nil {
		// 记下上报事件被拒绝，写失败不改变结果
		_ = s.audit(ctx, nil, nil, "flush_pad_events", "batch", audit.Deny)
		return Account{}, err
	}
	return acc, nil
}

// FlushPadEvents 收下示教器补传的一批事件；正常返回就表示每条都有定论，示教器可整批删掉。
// 结构坏的永久拒绝，时刻耗时越界的夹到边界照收；暂时性故障整批报错，不混进拒绝行。
func (s *Stats) FlushPadEvents(ctx context.Context, token string, sentAtMs int64, items []PadEventIn) (PadEventFlushResult, error) {
	// 先记收到时刻，时钟偏差和入库时间都用它
	received := time.Now().UTC()
	// 先确认会话仍有效，不通过已留拒绝审计
	acc, err := s.AuthorizePadEvents(ctx, token)
	// 会话无效或账号已停用，拒绝继续
	if err != nil {
		return PadEventFlushResult{}, err
	}
	// 整批共用一个时钟偏差，平板没报时刻就空着
	var skew *int64
	// 零和负数当没报
	if sentAtMs > 0 {
		// 厂端钟减平板钟，正数说明平板慢
		d := received.UnixMilli() - sentAtMs
		// 报了时刻才记偏差
		skew = &d
	}
	// 拒绝栏先备成空列表，回包里不出空值
	out := PadEventFlushResult{Rejected: []PadEventReject{}}
	// 通过校验的行，等着整批写
	rows := make([]PadEvent, 0, len(items))
	// 每行对应送来时的下标，库不收时要指回去
	from := make([]int, 0, len(items))
	// 逐条校验，坏的只拒它自己
	for i, item := range items {
		// 校验并规整成落库行，有原因就是拒绝
		row, reason := padEventRow(s.store.FactoryID(), item)
		// 结构坏的永久拒绝，不影响其它条
		if reason != "" {
			// 带上下标和身份，便于对回送来的那条
			out.Rejected = append(out.Rejected, PadEventReject{Index: i, ID: clipRunes(item.ID, padEventMaxEchoID), Error: reason})
			continue
		}
		// 收到时刻和偏差由厂端填，不信平板
		row.CreatedAt, row.ClockSkewMs = received, skew
		// 收进待写的行
		rows = append(rows, row)
		// 同步记下它原来排第几
		from = append(from, i)
	}
	// 示教器已断开就整批返回，别拿着断掉的请求去写库
	if err := ctx.Err(); err != nil {
		return PadEventFlushResult{}, err
	}
	// 整批写库，身份已有的跳过
	merged, err := s.store.MergePadEvents(ctx, rows)
	// 库暂时不可用则整批报错，示教器留着下次再传
	if err != nil {
		return PadEventFlushResult{}, err
	}
	// 库不收的几条补进拒绝栏
	for _, k := range merged.Unstorable {
		// 换回送来时的下标
		i := from[k]
		// 再传也收不下，算永久拒绝
		out.Rejected = append(out.Rejected, PadEventReject{Index: i, ID: clipRunes(items[i].ID, padEventMaxEchoID), Error: padRejectUnstorable})
	}
	// 拒绝行按送来的顺序排，看着不跳
	slices.SortFunc(out.Rejected, func(a, b PadEventReject) int { return a.Index - b.Index })
	// 新入库的照库里实际写了几行算
	out.Stored = merged.Stored
	// 剩下的就是收过的和同批重复的
	out.Duplicate = len(items) - out.Stored - len(out.Rejected)
	// 有拒绝就记一条日志，示教器不会再传，只能从这里查
	if len(out.Rejected) > 0 {
		// 一批只记一条，带第一条的原因
		slog.Warn("pad events rejected", "accountId", acc.ID, "count", len(out.Rejected), "total", len(items),
			"firstId", out.Rejected[0].ID, "firstError", out.Rejected[0].Error)
	}
	// 整批只记一条审计，再把结果交回
	return out, s.audit(ctx, &acc.ID, nil, "flush_pad_events", "batch", audit.Allow)
}

// padEventRow 把一条事件校验、夹取、清洗成落库行；第二个值非空就是永久拒绝的原因。
func padEventRow(factoryID uuid.UUID, in PadEventIn) (PadEvent, string) {
	// 没能解成事件的直接拒绝
	if in.Malformed {
		return PadEvent{}, padRejectEvent
	}
	// 事件身份必须合法，去重全靠它
	eventID, err := uuid.Parse(in.ID)
	// 解析不了或是零值都不算身份
	if err != nil || eventID == uuid.Nil {
		return PadEvent{}, padRejectID
	}
	// 安装标识必须合法，查丢没丢要靠它
	installID, err := uuid.Parse(in.InstallID)
	// 解析不了或是零值都不算标识
	if err != nil || installID == uuid.Nil {
		return PadEvent{}, padRejectInstallID
	}
	// 人可以没有，带了就必须合法；在不在名册不管
	personID, ok := optionalUUID(in.PersonID)
	// 带了却解析不了，拒绝这条
	if !ok {
		return PadEvent{}, padRejectPersonID
	}
	// 设备可以没有，带了就必须合法
	clientID, ok := optionalUUID(in.ClientID)
	// 带了却解析不了，拒绝这条
	if !ok {
		return PadEvent{}, padRejectClientID
	}
	// 发生时的厂可以没有，带了就必须合法
	at, ok := optionalUUID(in.FactoryID)
	// 带了却解析不了，拒绝这条
	if !ok {
		return PadEvent{}, padRejectFactoryID
	}
	// 别厂的事件不收，免得混进本厂统计
	if at != nil && *at != factoryID {
		return PadEvent{}, padRejectFactory
	}
	// 序号为负说明这条已经坏了
	if in.Seq < 0 {
		return PadEvent{}, padRejectSeq
	}
	// 进程启动次数不会是负数
	if in.ProcSeq < 0 {
		return PadEvent{}, padRejectProcSeq
	}
	// 版本号不会是负数
	if in.AppVersion < 0 {
		return PadEvent{}, padRejectAppVersion
	}
	// 类型只看写法，不认识的新类型照收
	if !padEventKindRe.MatchString(in.Kind) {
		return PadEvent{}, padRejectKind
	}
	// 结果同样只看写法
	if !padEventResultRe.MatchString(in.Result) {
		return PadEvent{}, padRejectResult
	}
	// 补充内容规整成库一定能收的写法
	detail, reason := cleanPadDetail(in.Detail)
	// 不是对象、解不开或太大，拒绝这条
	if reason != "" {
		return PadEvent{}, reason
	}
	// 平板钟不可信，越界的夹到边界照收
	occurred := min(max(in.OccurredAtMs, padEventMinAt), padEventMaxAt)
	return PadEvent{
		ID:             eventID,
		InstallID:      installID,
		Seq:            in.Seq,
		ProcSeq:        in.ProcSeq,
		PadID:          cleanPadText(in.PadID, padEventMaxPadID),
		PersonID:       personID,
		ClientID:       clientID,
		AppVersion:     in.AppVersion,
		AppVersionName: cleanPadText(in.AppVersionName, padEventMaxVersionName),
		Kind:           in.Kind,
		Result:         in.Result,
		Reason:         cleanPadText(in.Reason, padEventMaxReason),
		DurationMs:     clampPadMillis(in.DurationMs, padEventMaxDurationMs),
		Detail:         detail,
		OccurredAt:     time.UnixMilli(occurred).UTC(),
		UpMs:           clampPadMillis(in.UpMs, 0),
	}, ""
}

// optionalUUID 空串当没有；带了却不合法时第二个值为假。
func optionalUUID(raw string) (*uuid.UUID, bool) {
	// 空串就是当时没有，不算错
	if raw == "" {
		return nil, true
	}
	// 带了就按身份解析
	got, err := uuid.Parse(raw)
	// 解析不了就说明不合法
	if err != nil {
		return nil, false
	}
	return &got, true
}

// clampPadMillis 负数当没带；limit 大于零时超出的按它记。
func clampPadMillis(v *int64, limit int64) *int64 {
	// 没带或为负都当没有
	if v == nil || *v < 0 {
		return nil
	}
	// 另拷一份，不和入参共用
	n := *v
	// 定了上限才夹
	if limit > 0 {
		// 超出的按上限记，不丢整条
		n = min(n, limit)
	}
	return &n
}

// cleanPadText 去掉控制字符再截到上限字数，免得库拒收或撑乱页面。
func cleanPadText(s string, limit int) string {
	// 逐字过一遍，控制字符丢掉，坏编码换成替换字符
	s = strings.Map(func(r rune) rune {
		// 含 0x00、换行等一律去掉
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	// 去干净之后再按字数截
	return clipRunes(s, limit)
}

// clipRunes 按字数截断，不切坏多字节文字。
func clipRunes(s string, limit int) string {
	// 从头数到上限，记着走了几个字
	n := 0
	// 按字走，下标落在字的开头
	for i := range s {
		// 已满上限就在这里截断
		if n == limit {
			return s[:i]
		}
		// 又走过一个字
		n++
	}
	return s
}

// cleanPadDetail 把补充内容解开再重新写出：坏编码变成替换字符，0x00 去掉，极大极小的数字换掉。
// 没带交回空；第二个值非空就是永久拒绝的原因。
func cleanPadDetail(raw []byte) ([]byte, string) {
	// 去掉首尾空白，好认出空值
	raw = bytes.TrimSpace(raw)
	// 没带和空值都当没有补充内容
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, ""
	}
	// 只收对象，数组和单个值解不进来
	var obj map[string]any
	// 解不开就拒绝，超出浮点范围的数字也在这里挡下
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, padRejectDetail
	}
	// 准备写出规整后的内容
	var buf bytes.Buffer
	// 用编码器写，才能关掉网页转义
	enc := json.NewEncoder(&buf)
	// 尖括号等不转义，免得平白变长撞上限
	enc.SetEscapeHTML(false)
	// 清洗后写出，失败当解不开处理
	if err := enc.Encode(cleanPadValue(obj)); err != nil {
		return nil, padRejectDetail
	}
	// 去掉编码器补的换行，按净内容算大小
	clean := bytes.TrimSpace(buf.Bytes())
	// 超过上限就拒绝，示教器自己已限在八千字节
	if len(clean) > padEventMaxDetail {
		return nil, padRejectDetailSize
	}
	return clean, ""
}

// cleanPadValue 逐层清洗：键和文字去掉库不收的 0x00，极大的数字换成空值，极小的换成零。
// 库里数字按十进制逐位存，指数写法读出来会展开成几百位，一条能胀几十倍。
func cleanPadValue(v any) any {
	// 按值的种类处理，真假和空值原样留下
	switch x := v.(type) {
	// 文字直接去掉
	case string:
		// 只去真正的 0x00，字面写出来的转义不动
		return strings.ReplaceAll(x, "\x00", "")
	// 数字只看大小
	case float64:
		// 太大的换成空值，看得出这里原本有问题
		if math.Abs(x) >= padDetailMaxNumber {
			return nil
		}
		// 太小的当零，负零也一并归成零
		if math.Abs(x) < padDetailMinNumber {
			return 0.0
		}
		return x
	// 数组逐个处理
	case []any:
		// 原地换掉每个元素
		for i := range x {
			// 往下一层接着洗
			x[i] = cleanPadValue(x[i])
		}
		return x
	// 对象连键一起处理
	case map[string]any:
		// 另起一份装结果，边遍历边改键会乱
		out := make(map[string]any, len(x))
		// 逐个键值去掉
		for k, item := range x {
			// 键也可能混进 0x00
			key := strings.ReplaceAll(k, "\x00", "")
			// 去掉后和原有的键撞名，留原有的那个
			if _, taken := x[key]; taken && key != k {
				continue
			}
			// 值往下一层接着洗
			out[key] = cleanPadValue(item)
		}
		return out
	// 其余种类不用洗
	default:
		return v
	}
}

const (
	PadDetailPrefix = store.PadDetailPrefix // 按补充内容分组或过滤时的键名前缀

	padEventsDefaultLimit = 100 // 明细不带条数时的默认条数
	padEventsMaxLimit     = 500 // 明细一次最多几条，补充内容可能很大
)

// PadEventStats 是事件统计的回包，带上实际生效的查询条件。
type PadEventStats struct {
	From      time.Time         `json:"from"`      // 起始时刻，含
	To        time.Time         `json:"to"`        // 结束时刻，不含
	By        string            `json:"by"`        // 按哪个时刻切：occurred / received
	TZ        string            `json:"tz"`        // 切日时区名
	Group     []string          `json:"group"`     // 选的维度
	Rows      []PadEventStatRow `json:"rows"`      // 各组汇总，条数多的在前
	Total     int64             `json:"total"`     // 命中的事件总数，含被截掉的组
	Truncated bool              `json:"truncated"` // 组太多，后面的没列出
}

// PadEventStatRow 是统计的一行。
type PadEventStatRow struct {
	Dims          map[string]string `json:"dims"`          // 各维度的值，空的为空串
	Count         int64             `json:"count"`         // 条数
	DurationCount int64             `json:"durationCount"` // 带耗时的条数
	DurationMsSum int64             `json:"durationMsSum"` // 耗时合计毫秒
	DurationMsAvg int64             `json:"durationMsAvg"` // 平均耗时毫秒，只算带耗时的
	SeqMin        int64             `json:"seqMin"`        // 组内最小序号
	SeqMax        int64             `json:"seqMax"`        // 组内最大序号
}

// PadEventPage 是事件明细的回包。
type PadEventPage struct {
	Items     []PadEventRow `json:"items"`     // 完整事件，新的在前
	Truncated bool          `json:"truncated"` // 后面还有没列出的
}

// PadEventRow 是一条对外的完整事件。
type PadEventRow struct {
	ID             uuid.UUID       `json:"id"`                    // 事件身份
	InstallID      uuid.UUID       `json:"installId"`             // 安装标识
	Seq            int64           `json:"seq"`                   // 安装内连续序号
	ProcSeq        int64           `json:"procSeq"`               // 安装内第几次进程启动
	PadID          string          `json:"padId"`                 // 平板标识
	PersonID       string          `json:"personId"`              // 当时登录的人；没人为空串
	ClientID       string          `json:"clientId"`              // 当时绑定的设备；没绑为空串
	AppVersion     int64           `json:"appVersion"`            // 当时 versionCode
	AppVersionName string          `json:"appVersionName"`        // 当时 versionName
	Kind           string          `json:"kind"`                  // 事件类型
	Result         string          `json:"result"`                // 结果
	Reason         string          `json:"reason"`                // 原因
	DurationMs     *int64          `json:"durationMs,omitempty"`  // 耗时毫秒；没有不带
	OccurredAt     time.Time       `json:"occurredAt"`            // 平板墙钟时刻，可能不准
	UpMs           *int64          `json:"upMs,omitempty"`        // 开机以来毫秒；没有不带
	ClockSkewMs    *int64          `json:"clockSkewMs,omitempty"` // 厂端钟减平板钟毫秒；没有不带
	CreatedAt      time.Time       `json:"createdAt"`             // 厂端首次收到的时间
	Detail         json.RawMessage `json:"detail"`                // 补充内容；没有为空对象
}

// ValidPadEventDim 是否是统计能选的维度。
func ValidPadEventDim(dim string) bool {
	// 白名单只在存储层留一份
	return store.ValidPadEventDim(dim)
}

// ValidPadDetailKey 补充内容的键名写法是否合规。
func ValidPadDetailKey(key string) bool {
	// 键名规则只在存储层留一份
	return store.ValidPadDetailKey(key)
}

// requirePadEventView 查事件前先认人再看只读权；没有权限直接拒绝，不退成只看自己。
func (s *Stats) requirePadEventView(ctx context.Context, token, action, target string) (Account, error) {
	// 先确认会话仍有效，过期或停用直接拒绝
	acc, err := s.RequireActive(ctx, token)
	// 会话无效或账号已停用，拒绝继续
	if err != nil {
		// 记下查看被拒绝，写失败不改变结果
		_ = s.audit(ctx, nil, nil, action, target, audit.Deny)
		return Account{}, err
	}
	// 事件是全厂质量数据，只给能看全厂的人
	if err := s.can(ctx, acc, permView); err != nil {
		// 记下是谁被拒绝，写失败不改变结果
		_ = s.audit(ctx, &acc.ID, nil, action, target, audit.Deny)
		return Account{}, err
	}
	return acc, nil
}

// ListPadEventStats 按维度汇总全厂事件；维度和过滤由接口层先验过。
func (s *Stats) ListPadEventStats(ctx context.Context, token string, f PadEventFilter, group []string, loc *time.Location) (PadEventStats, error) {
	// 先认人再看权限，被拒已留审计
	acc, err := s.requirePadEventView(ctx, token, "list_pad_event_stats", "stats")
	// 没通过就停，一行都不给
	if err != nil {
		return PadEventStats{}, err
	}
	// 在库里按维度汇总
	rows, total, truncated, err := s.store.PadEventStats(ctx, f, group, loc)
	// 汇总失败则统计中止
	if err != nil {
		// 记下查看失败，写失败不改变结果
		_ = s.audit(ctx, &acc.ID, nil, "list_pad_event_stats", "stats", audit.Deny)
		return PadEventStats{}, err
	}
	// 带回实际生效的条件，缺省值调用方也看得见
	out := PadEventStats{
		From: f.From.UTC(), To: f.To.UTC(), By: "occurred", TZ: loc.String(), Group: group,
		Rows: make([]PadEventStatRow, 0, len(rows)), Total: total, Truncated: truncated,
	}
	// 换成按收到时刻切的要说清楚
	if f.ByReceived {
		// 和请求参数用同一个词
		out.By = "received"
	}
	// 逐组补上平均耗时
	for _, r := range rows {
		// 先收下库里算好的各项
		row := PadEventStatRow{
			Dims: r.Dims, Count: r.Count, DurationCount: r.DurationCount, DurationMsSum: r.DurationMsSum,
			SeqMin: r.SeqMin, SeqMax: r.SeqMax,
		}
		// 一条带耗时的都没有就留零，免得除零
		if r.DurationCount > 0 {
			// 只按带耗时的条数平均
			row.DurationMsAvg = r.DurationMsSum / r.DurationCount
		}
		// 收进结果，保持条数多的在前
		out.Rows = append(out.Rows, row)
	}
	// 成功后记下看了哪些维度，再把结果交回
	return out, s.audit(ctx, &acc.ID, nil, "list_pad_event_stats", strings.Join(group, ","), audit.Allow)
}

// ListPadEvents 从新到旧列出全厂的完整事件；条数为零取默认，超上限按上限。
func (s *Stats) ListPadEvents(ctx context.Context, token string, f PadEventFilter, limit int) (PadEventPage, error) {
	// 先认人再看权限，被拒已留审计
	acc, err := s.requirePadEventView(ctx, token, "list_pad_events", "events")
	// 没通过就停，一行都不给
	if err != nil {
		return PadEventPage{}, err
	}
	// 没带条数就用默认
	if limit <= 0 {
		// 默认一百条
		limit = padEventsDefaultLimit
	}
	// 按上限收住再取，免得一次拖满库
	rows, truncated, err := s.store.ListPadEvents(ctx, f, min(limit, padEventsMaxLimit))
	// 明细读失败则中止
	if err != nil {
		// 记下查看失败，写失败不改变结果
		_ = s.audit(ctx, &acc.ID, nil, "list_pad_events", "events", audit.Deny)
		return PadEventPage{}, err
	}
	// 没有事件时也回空列表，不回空值
	out := PadEventPage{Items: make([]PadEventRow, 0, len(rows)), Truncated: truncated}
	// 逐条收成对外的写法
	for _, r := range rows {
		// 保持新的在前
		out.Items = append(out.Items, padEventOut(r))
	}
	// 成功后记审计，再把结果交回
	return out, s.audit(ctx, &acc.ID, nil, "list_pad_events", "events", audit.Allow)
}

// padEventOut 把落库行收成对外的完整事件。
func padEventOut(r PadEvent) PadEventRow {
	// 没带补充内容的回空对象，看的人不必另判空值
	detail := json.RawMessage(r.Detail)
	// 库里是空值才补
	if len(detail) == 0 {
		// 空对象和示例写法一致
		detail = json.RawMessage("{}")
	}
	return PadEventRow{
		ID: r.ID, InstallID: r.InstallID, Seq: r.Seq, ProcSeq: r.ProcSeq, PadID: r.PadID,
		PersonID: uuidText(r.PersonID), ClientID: uuidText(r.ClientID),
		AppVersion: r.AppVersion, AppVersionName: r.AppVersionName,
		Kind: r.Kind, Result: r.Result, Reason: r.Reason, DurationMs: r.DurationMs,
		OccurredAt: r.OccurredAt.UTC(), UpMs: r.UpMs, ClockSkewMs: r.ClockSkewMs, CreatedAt: r.CreatedAt.UTC(),
		Detail: detail,
	}
}

// uuidText 可空身份换成文字，没有为空串。
func uuidText(v *uuid.UUID) string {
	// 没有就回空串，不回空值
	if v == nil {
		return ""
	}
	// 照标准写法给出
	return v.String()
}
