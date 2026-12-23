package store

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"wmesh/factory/internal/platform/domain"
)

// padEventBatch 一条插入语句最多带几行；太多会撑大库连接缓存的语句。
const padEventBatch = 100

const (
	PadStatsMaxRows = 1000      // 统计最多回几行，多的截掉
	PadDetailPrefix = "detail." // 按补充内容分组或过滤时，键前面带的字样
)

// 统计能选的固定维度；另可用 detail. 加键名。
const (
	PadDimKind    = "kind"    // 按事件类型
	PadDimResult  = "result"  // 按结果
	PadDimReason  = "reason"  // 按原因
	PadDimVersion = "version" // 按示教器版本，回包里占两个键
	PadDimClient  = "client"  // 按设备
	PadDimPad     = "pad"     // 按平板
	PadDimPerson  = "person"  // 按人
	PadDimInstall = "install" // 按安装标识，可看序号缺口
	PadDimDay     = "day"     // 按给定时区的日
)

var padDetailKeyRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,30}$`) // 补充内容键名的写法

// PadEvent 是一条示教器使用事件的落库行；身份和时刻都是发生那一刻的。
type PadEvent struct {
	ID             uuid.UUID  `gorm:"type:uuid;primaryKey"` // 示教器生成的事件身份
	FactoryID      uuid.UUID  `gorm:"type:uuid;not null"`   // 收下事件的工厂，写入时由本层补
	InstallID      uuid.UUID  `gorm:"type:uuid;not null"`   // 示教器这次安装的标识
	Seq            int64      `gorm:"not null"`             // 这次安装内的连续序号
	ProcSeq        int64      `gorm:"not null"`             // 这次安装内第几次进程启动
	PadID          string     `gorm:"not null"`             // 平板标识；读不到为空串
	PersonID       *uuid.UUID `gorm:"type:uuid"`            // 当时登录的人；没人为空
	ClientID       *uuid.UUID `gorm:"type:uuid"`            // 当时绑定的设备；未对臂为空
	AppVersion     int64      `gorm:"not null"`             // 当时示教器 versionCode
	AppVersionName string     `gorm:"not null"`             // 当时示教器 versionName
	Kind           string     `gorm:"not null"`             // 事件类型短码
	Result         string     `gorm:"not null"`             // 结果短码
	Reason         string     `gorm:"not null"`             // 原因短码或短文字
	DurationMs     *int64     // 耗时毫秒；没有为空
	Detail         []byte     `gorm:"type:jsonb"` // 补充内容 JSON 对象；没带为空
	OccurredAt     time.Time  `gorm:"not null"`   // 平板墙钟时刻，可能不准
	UpMs           *int64     // 平板开机以来毫秒；没带为空
	ClockSkewMs    *int64     // 厂端钟减平板钟毫秒；没报为空
	CreatedAt      time.Time  `gorm:"not null"` // 厂端首次收到的时间
}

// 指定落库表名，避免查询时按类型名去猜。
func (PadEvent) TableName() string { return "pad_events" }

// PadEventMerge 是一批事件的写入结果；其余没列出的都是早已收过的。
type PadEventMerge struct {
	Stored     int   // 这次实际新写入的条数
	Unstorable []int // 库不收的那几条在入参里的下标，从小到大
}

// MergePadEvents 整批写入事件，身份已有的跳过、不改已存内容；同批重复的只留第一条。
// 有数据库不收的坏数据时退回逐条写，只剔出坏的；连接中断等其它错误整批交回，重传靠身份去重。
func (s *Store) MergePadEvents(ctx context.Context, events []PadEvent) (PadEventMerge, error) {
	// 一条都没有就不碰库。
	if len(events) == 0 {
		return PadEventMerge{}, nil
	}
	// 另拷一份再补工厂，不改调用方手里的。
	rows := append([]PadEvent(nil), events...)
	// 逐条补上本厂归属，不信调用方带的。
	for i := range rows {
		// 归属只认打开的这家厂。
		rows[i].FactoryID = s.factoryID
	}
	// 整批在一个事务里写，中途出错一条都不留。
	stored, err := s.insertPadEvents(ctx, rows)
	// 整批写成就不必再逐条试。
	if err == nil {
		return PadEventMerge{Stored: stored}, nil
	}
	// 不是坏数据就整批交回，留给示教器下次重传。
	if !domain.IsDataError(err) {
		return PadEventMerge{}, err
	}
	// 从零记起，逐条写成的往上加。
	var out PadEventMerge
	// 按原顺序逐条写，找出库不收的那几条。
	for i := range rows {
		// 单独写这一条，坏了不连累别的。
		n, err := s.insertPadEvents(ctx, rows[i:i+1])
		// 坏数据再传也收不下，记下位置接着写下一条。
		if domain.IsDataError(err) {
			// 只记下标，原因由上层统一说。
			out.Unstorable = append(out.Unstorable, i)
			continue
		}
		// 其它库错整批交回，已写进去的下次算重复。
		if err != nil {
			return PadEventMerge{}, err
		}
		// 新写入才加一，早已收过的加零。
		out.Stored += n
	}
	return out, nil
}

// insertPadEvents 在一个事务里写入这几行，身份已有的跳过，交回实际新写入几行。
func (s *Store) insertPadEvents(ctx context.Context, rows []PadEvent) (int, error) {
	// 撞上已有身份就跳过，首次收到的为准。
	skip := clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, DoNothing: true}
	// 分几条语句写，仍在同一个事务里。
	res := s.db.WithContext(ctx).Clauses(skip).CreateInBatches(rows, padEventBatch)
	// 出错时整个事务已撤回，行数不作数。
	return int(res.RowsAffected), res.Error
}

// PadDetailMatch 是一条补充内容过滤：顶层键的文字值要正好相等。
type PadDetailMatch struct {
	Key   string // 顶层键名
	Value string // 要等于的文字值
}

// PadEventFilter 是统计和明细共用的查询窗；零值或空的过滤项表示不限制。
type PadEventFilter struct {
	From       time.Time        // 起始时刻，含
	To         time.Time        // 结束时刻，不含
	ByReceived bool             // 为真按厂端收到时刻切，否则按平板时刻
	Kind       string           // 事件类型
	Result     string           // 结果
	Reason     string           // 原因
	PadID      string           // 平板标识
	AppVersion *int64           // 示教器 versionCode
	ClientID   *uuid.UUID       // 当时绑定的设备
	PersonID   *uuid.UUID       // 当时登录的人
	InstallID  *uuid.UUID       // 安装标识
	Detail     []PadDetailMatch // 补充内容过滤，全部满足才算
}

// PadEventStatRow 是一组事件的汇总。
type PadEventStatRow struct {
	Dims          map[string]string // 各维度的值，空的为空串
	Count         int64             // 条数
	DurationCount int64             // 带耗时的条数
	DurationMsSum int64             // 耗时合计毫秒，已封顶
	SeqMin        int64             // 组内最小序号
	SeqMax        int64             // 组内最大序号
}

// padEventStatScan 是统计查询的扫描行；最多四个维度，版本占两列，所以留五列。
type padEventStatScan struct {
	D1            string `gorm:"column:d1"`      // 第一个维度列
	D2            string `gorm:"column:d2"`      // 第二个维度列
	D3            string `gorm:"column:d3"`      // 第三个维度列
	D4            string `gorm:"column:d4"`      // 第四个维度列
	D5            string `gorm:"column:d5"`      // 第五个维度列
	Count         int64  `gorm:"column:n"`       // 条数
	DurationCount int64  `gorm:"column:dur_n"`   // 带耗时的条数
	DurationMsSum int64  `gorm:"column:dur_sum"` // 耗时合计
	SeqMin        int64  `gorm:"column:seq_min"` // 最小序号
	SeqMax        int64  `gorm:"column:seq_max"` // 最大序号
	Total         int64  `gorm:"column:total"`   // 截断前所有组的条数之和
}

// padStatColumn 是一个维度算出的一列。
type padStatColumn struct {
	name string // 回包里的键
	expr string // 取值的 SQL 片段，只来自本包写死的字样
	args []any  // 片段里的绑定参数
}

// ValidPadDetailKey 补充内容的键名写法是否合规。
func ValidPadDetailKey(key string) bool {
	// 只收字母开头的字母数字，不收路径写法
	return padDetailKeyRe.MatchString(key)
}

// ValidPadEventDim 是否是能分组的维度。
func ValidPadEventDim(dim string) bool {
	// 能换成固定片段的才算，和查询用同一张表
	_, ok := padStatColumns(dim, "", time.UTC)
	return ok
}

// padEventTimeColumn 选定的时刻列；只交回写死的列名。
func padEventTimeColumn(byReceived bool) string {
	// 平板钟不准时按厂端收到时刻看。
	if byReceived {
		return "e.created_at"
	}
	return "e.occurred_at"
}

// padStatColumns 把维度换成固定的取值片段；空值并成空串，不认识的维度第二个值为假。
func padStatColumns(dim, timeCol string, loc *time.Location) ([]padStatColumn, bool) {
	// 补充内容的键走绑定参数，不拼进语句。
	if key, ok := strings.CutPrefix(dim, PadDetailPrefix); ok {
		// 没有这个键和值为空并成一组。
		return []padStatColumn{{name: dim, expr: "COALESCE(e.detail->>?::text, '')", args: []any{key}}}, ValidPadDetailKey(key)
	}
	// 其余只认写死的几种。
	switch dim {
	// 类型、结果、原因的键名和列名一样。
	case PadDimKind, PadDimResult, PadDimReason:
		return []padStatColumn{{name: dim, expr: "e." + dim}}, true
	// 版本号留成数字，排序时九十九在一百前面。
	case PadDimVersion:
		return []padStatColumn{{name: "appVersion", expr: "e.app_version"}, {name: "appVersionName", expr: "e.app_version_name"}}, true
	// 当时绑定的设备，没绑为空串。
	case PadDimClient:
		return []padStatColumn{{name: "clientId", expr: "COALESCE(e.client_id::text, '')"}}, true
	// 平板标识本来就是文字。
	case PadDimPad:
		return []padStatColumn{{name: "padId", expr: "e.pad_id"}}, true
	// 当时登录的人，没人为空串。
	case PadDimPerson:
		return []padStatColumn{{name: "personId", expr: "COALESCE(e.person_id::text, '')"}}, true
	// 安装标识一定有值。
	case PadDimInstall:
		return []padStatColumn{{name: "installId", expr: "e.install_id::text"}}, true
	// 按给定时区切日，时刻列和查询窗用同一个。
	case PadDimDay:
		// 时区名走绑定参数。
		return []padStatColumn{{name: dim, expr: "to_char((" + timeCol + " AT TIME ZONE ?), 'YYYY-MM-DD')", args: []any{loc.String()}}}, true
	// 不认识的维度不给片段。
	default:
		return nil, false
	}
}

// padEventWhere 把查询窗和过滤拼进条件；表别名固定为 e，统计和明细共用。
func (s *Store) padEventWhere(q *gorm.DB, f PadEventFilter) *gorm.DB {
	// 时刻列只会是写死的两个之一。
	at := padEventTimeColumn(f.ByReceived)
	// 起点含、终点不含，相邻两段不重不漏。
	q = q.Where("e.factory_id = ? AND "+at+" >= ? AND "+at+" < ?", s.factoryID, f.From.UTC(), f.To.UTC())
	// 文字类过滤逐项看，空着就不限制。
	for _, m := range []struct {
		cond  string // 写死的条件
		value string // 要等于的值
	}{
		{"e.kind = ?", f.Kind}, {"e.result = ?", f.Result}, {"e.reason = ?", f.Reason}, {"e.pad_id = ?", f.PadID},
	} {
		// 带了值才加这一条。
		if m.value != "" {
			// 值走绑定参数。
			q = q.Where(m.cond, m.value)
		}
	}
	// 指定了版本就只看这一版；零也是有效值。
	if f.AppVersion != nil {
		// 按版本号数字比。
		q = q.Where("e.app_version = ?", *f.AppVersion)
	}
	// 指定了设备就只看这一台。
	if f.ClientID != nil {
		// 没绑设备的事件不会命中。
		q = q.Where("e.client_id = ?", *f.ClientID)
	}
	// 指定了人就只看他登录时的。
	if f.PersonID != nil {
		// 没人登录时的事件不会命中。
		q = q.Where("e.person_id = ?", *f.PersonID)
	}
	// 指定了安装就只看这一次安装的。
	if f.InstallID != nil {
		// 清过数据的平板会有好几个安装标识。
		q = q.Where("e.install_id = ?", *f.InstallID)
	}
	// 补充内容过滤逐条加，全部满足才算。
	for _, m := range f.Detail {
		// 键和值都走绑定参数，不拼进语句。
		q = q.Where("e.detail->>?::text = ?", m.Key, m.Value)
	}
	return q
}

// PadEventStats 按维度汇总查询窗内的事件，条数多的在前；交回各行、命中总数和是否截断。
// 维度由调用方先验过，这里遇到不认识的直接报错。
func (s *Store) PadEventStats(ctx context.Context, f PadEventFilter, group []string, loc *time.Location) ([]PadEventStatRow, int64, bool, error) {
	// 选定的时刻列，切日和查询窗共用。
	at := padEventTimeColumn(f.ByReceived)
	// 各维度要出的列，按选的先后排。
	var cols []padStatColumn
	// 逐个维度换成固定片段。
	for _, dim := range group {
		// 查白名单取片段。
		got, ok := padStatColumns(dim, at, loc)
		// 不认识就停，绝不把外来文字拼进语句。
		if !ok {
			// 接口层已拦过，走到这里是代码写错。
			return nil, 0, false, fmt.Errorf("unknown pad event dimension %q", dim)
		}
		// 版本会一次加两列。
		cols = append(cols, got...)
	}
	// 一个维度都没有，或多到扫描行放不下，都不查。
	if len(cols) == 0 || len(cols) > 5 {
		// 带上列数，便于从日志看出错在哪。
		return nil, 0, false, fmt.Errorf("pad event stats need 1 to 5 columns, got %d", len(cols))
	}
	// 分别攒内层选列、外层选列、外层分组列和内层的绑定参数。
	var inner, outer, keys []string
	// 参数次序要和内层问号一致。
	var args []any
	// 内层算出带别名的列，外层只认别名。
	for i, c := range cols {
		// 别名只由序号拼成。
		alias := fmt.Sprintf("d%d", i+1)
		// 内层算值并起别名。
		inner = append(inner, c.expr+" AS "+alias)
		// 外层统一转成文字，扫描行好接。
		outer = append(outer, "g."+alias+"::text AS "+alias)
		// 分组和排序用没转文字的原值。
		keys = append(keys, "g."+alias)
		// 收下这一列的绑定参数。
		args = append(args, c.args...)
	}
	// 子查询先裁窗、算维度列，外层只管分组。
	sub := s.padEventWhere(s.db.Table("pad_events AS e").Select(strings.Join(inner, ", ")+", e.duration_ms, e.seq", args...), f)
	// 分组列拼成一串，分组和排序共用。
	by := strings.Join(keys, ", ")
	// 准备承接每组的汇总。
	var scan []padEventStatScan
	// 总数用窗口函数在截断前算，和各行出自同一次查询，不会对不上；多取一行好知道有没有截断。
	err := s.db.WithContext(ctx).Table("(?) AS g", sub).
		Select(strings.Join(outer, ", ") + ", COUNT(*) AS n, COUNT(g.duration_ms) AS dur_n, " + cappedSum("g.duration_ms") +
			" AS dur_sum, MIN(g.seq) AS seq_min, MAX(g.seq) AS seq_max, (SUM(COUNT(*)) OVER ())::bigint AS total").
		Group(by).Order("n DESC, " + by).Limit(PadStatsMaxRows + 1).Scan(&scan).Error
	// 查询失败就交回，不给半截结果。
	if err != nil {
		return nil, 0, false, err
	}
	// 多出那一行说明后面还有。
	truncated := len(scan) > PadStatsMaxRows
	// 只留上限以内的。
	scan = scan[:min(len(scan), PadStatsMaxRows)]
	// 一组都没有时总数就是零。
	var total int64
	// 每行带的总数都一样，取第一行的。
	if len(scan) > 0 {
		// 含被截掉的那些组。
		total = scan[0].Total
	}
	// 按行数备好结果。
	out := make([]PadEventStatRow, 0, len(scan))
	// 逐组收成对外的行，保持排好的先后。
	for _, r := range scan {
		// 按列序取值，没用到的列是空串。
		values := [...]string{r.D1, r.D2, r.D3, r.D4, r.D5}
		// 维度值按回包的键存。
		dims := make(map[string]string, len(cols))
		// 列和键一一对应。
		for i, c := range cols {
			// 空值已在库里并成空串。
			dims[c.name] = values[i]
		}
		// 收进结果。
		out = append(out, PadEventStatRow{
			Dims: dims, Count: r.Count, DurationCount: r.DurationCount, DurationMsSum: r.DurationMsSum,
			SeqMin: r.SeqMin, SeqMax: r.SeqMax,
		})
	}
	return out, total, truncated, nil
}

// ListPadEvents 按选定时刻从新到旧列出查询窗内的完整事件；第二个值表示后面还有没列出的。
func (s *Store) ListPadEvents(ctx context.Context, f PadEventFilter, limit int) ([]PadEvent, bool, error) {
	// 准备承接明细行。
	var rows []PadEvent
	// 时刻相同按序号倒排，再相同按身份定序；多取一行好知道有没有截断。
	err := s.padEventWhere(s.db.WithContext(ctx).Table("pad_events AS e").Select("e.*"), f).
		Order(padEventTimeColumn(f.ByReceived) + " DESC, e.seq DESC, e.id DESC").Limit(limit + 1).Scan(&rows).Error
	// 查询失败就交回，不给半截结果。
	if err != nil {
		return nil, false, err
	}
	// 多取的那行只用来判断，不交出去。
	return rows[:min(len(rows), limit)], len(rows) > limit, nil
}
