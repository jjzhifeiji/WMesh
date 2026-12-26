package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"wmesh/factory/internal/platform/applog"
	"wmesh/factory/internal/platform/audit"
	"wmesh/factory/internal/platform/domain"
	"wmesh/factory/internal/store"
)

const padRecentLimit = 100 // 示教器最近焊次条数上限

const weldClockWarnSkew = 10 * time.Minute // 焊完时间比厂端钟超前这么久以上记一条告警；只做监控，焊次照收

const (
	weldRunsDefaultLimit = 200  // 下钻不带条数时每页默认条数
	weldRunsMaxLimit     = 1000 // 下钻每页最多条数，免得一次拖满库
)

// weldDemoNS 演示焊次的稳定命名空间，同一厂重复写入仍是原身份。
var weldDemoNS = uuid.MustParse("7c2e1a90-6b4d-4f11-9c3a-0b8e5d2f1748")

const weldDemoCount = 45 // 一次写入的演示焊次数

const (
	wanPushRetryMin    = 5 * time.Second // 焊汇总上送失败后第一次等多久再推
	wanPushRetryMax    = 5 * time.Minute // 焊汇总上送退避封顶，WAN 久断也不拖太久
	wanPushSignRetries = 2               // 签名被 WAN 拒时每批最多补推几次：回包已校正时差，厂钥真不对也不一直打
)

// errWeldLocalRead 标记读本厂焊汇总失败，后台上送据此退避重试。
var errWeldLocalRead = errors.New("read local weld summaries")

// WeldWANPoster 把无人员组织的焊汇总交给 WAN；测试可空。
// 暂时送不出（连不上、5xx、读不到钥）交回 ErrWANUnreachable，后台会退避重试；签名被拒交回 ErrWANSignatureRejected，每批限次重试；其它错误不重试。
type WeldWANPoster interface {
	// 把不含人员组织的焊汇总交给广域侧
	PostWeldSummaries(ctx context.Context, factoryID uuid.UUID, rows []WeldWANSummary) error
}

// Stats 管焊长时长汇聚与厂端报表。
type Stats struct {
	*kernel                 // 共用本厂库、审计和在线计数
	demoEnabled atomic.Bool // 只开发版打开：放开写入演示焊次；默认关，生产一条都不写
}

// SetDemoData 开发版放开写入演示焊次；生产保持关，关着时入口当作不存在。
func (s *Stats) SetDemoData(on bool) {
	// 原子记下开关，请求并发读时不会读到半截
	s.demoEnabled.Store(on)
}

// WeldWANSummary 是上送 WAN 的一粒，不含人员组织。
type WeldWANSummary struct {
	Day         string `json:"day"`         // 本厂时区日期 YYYY-MM-DD，WAN 照收不再切日
	ProjectName string `json:"projectName"` // 工程名快照或未关联
	WeldKind    string `json:"weldKind"`    // 焊接模式
	RunCount    int64  `json:"runCount"`    // 该粒次数
	LengthMM    int64  `json:"lengthMm"`    // 该粒焊长毫米
	DurationSec int64  `json:"durationSec"` // 该粒时长秒
}

// PadWorkSnap 是登录时钉死的工作上下文，供本机写焊事实。
type PadWorkSnap struct {
	Direct    bool       `json:"direct"`              // 厂直属
	OrgUnitID *uuid.UUID `json:"orgUnitId,omitempty"` // 现在的所属组织，只给示教器显示
	OrgPath   []PathNode `json:"orgPath"`             // 该组织当前路径
}

// WeldFlushResult 是本机待发汇聚结果；拒绝的条仍留本机。
type WeldFlushResult struct {
	Accepted []uuid.UUID  `json:"accepted"` // 已写入或幂等命中
	Rejected []WeldReject `json:"rejected"` // 未写入，本机应保留
}

// WeldReject 是单条汇聚失败原因。
type WeldReject struct {
	ID    uuid.UUID `json:"id"`    // 事实身份
	Error string    `json:"error"` // 英文业务错误
}

// PadProjectStat 是当前人按工程的合计。
type PadProjectStat struct {
	ProjectID   *uuid.UUID `json:"projectId,omitempty"` // 工程身份
	ProjectName string     `json:"projectName"`         // 工程名或未关联
	RunCount    int64      `json:"runCount"`            // 次数
	LengthMM    int64      `json:"lengthMm"`            // 焊长毫米
	DurationSec int64      `json:"durationSec"`         // 时长秒
}

// PadWeldRun 是当前人的一次起停。
type PadWeldRun struct {
	ID          uuid.UUID  `json:"id"`                  // 事实身份
	ProjectID   *uuid.UUID `json:"projectId,omitempty"` // 工程身份
	ProjectName string     `json:"projectName"`         // 工程名快照
	WeldKind    string     `json:"weldKind"`            // 焊接模式
	LengthMM    int64      `json:"lengthMm"`            // 本段焊长毫米
	DurationSec int64      `json:"durationSec"`         // 本段时长秒
	OccurredAt  string     `json:"occurredAt"`          // RFC3339 焊完时间
}

// PadWeldStats 是当前登录人合计、按工程和最近焊次。
type PadWeldStats struct {
	LengthMM    int64            `json:"lengthMm"`    // 已汇聚焊长毫米
	DurationSec int64            `json:"durationSec"` // 已汇聚时长秒
	RunCount    int64            `json:"runCount"`    // 已汇聚次数
	Work        PadWorkSnap      `json:"work"`        // 当前分配快照，给新事实用
	Projects    []PadProjectStat `json:"projects"`    // 按工程合计
	Recent      []PadWeldRun     `json:"recent"`      // 最近焊次，新的在前
}

// WeldReportRow 是厂端报表一行。
type WeldReportRow struct {
	PersonID    *uuid.UUID `json:"personId,omitempty"`    // 当时登录人
	LoginName   string     `json:"loginName,omitempty"`   // 登录名
	DisplayName string     `json:"displayName,omitempty"` // 显示名
	OrgUnitID   *uuid.UUID `json:"orgUnitId,omitempty"`   // 人现在的所属组织
	OrgPath     []PathNode `json:"orgPath,omitempty"`     // 该组织当前路径
	Day         string     `json:"day,omitempty"`         // 报表时区日期 YYYY-MM-DD
	ProjectID   *uuid.UUID `json:"projectId,omitempty"`   // 工程身份
	ProjectName string     `json:"projectName,omitempty"` // 工程名
	LengthMM    int64      `json:"lengthMm"`              // 该组焊长毫米
	DurationSec int64      `json:"durationSec"`           // 该组时长秒
	RunCount    int64      `json:"runCount"`              // 该组次数
}

// WeldRunRow 是一次起停下钻行。
type WeldRunRow struct {
	ID          uuid.UUID  `json:"id"`                  // 事实身份
	PersonID    uuid.UUID  `json:"personId"`            // 当时登录人
	LoginName   string     `json:"loginName"`           // 登录名
	DisplayName string     `json:"displayName"`         // 显示名
	OrgUnitID   *uuid.UUID `json:"orgUnitId,omitempty"` // 人现在的所属组织
	OrgPath     []PathNode `json:"orgPath"`             // 该组织当前路径
	ProjectID   *uuid.UUID `json:"projectId,omitempty"` // 工程身份
	ProjectName string     `json:"projectName"`         // 工程名快照
	WeldKind    string     `json:"weldKind"`            // 焊接模式
	LengthMM    int64      `json:"lengthMm"`            // 本段焊长毫米
	DurationSec int64      `json:"durationSec"`         // 本段时长秒
	OccurredAt  string     `json:"occurredAt"`          // RFC3339 焊完时间
	// 用了哪版工艺（D-109）；旧焊次两项都没有。
	ProjectRevision int64            `json:"projectRevision,omitempty"` // 开焊时工程修订
	Processes       []WeldRunProcess `json:"processes,omitempty"`       // 这次用到的工艺
}

// WeldRunProcess 是下钻行里的一条工艺：焊次记的身份、修订、摘要，加上现在能给这人看的名字和编号；不含参数值。
type WeldRunProcess struct {
	ProcessID uuid.UUID `json:"processId"`      // 工艺身份
	Revision  int64     `json:"revision"`       // 开焊时本机修订，可能落后，以摘要为准
	Digest    []byte    `json:"digest"`         // 正文 SHA-256
	Name      string    `json:"name,omitempty"` // 现在的显示名；已删或无权看就空着
	Code      string    `json:"code,omitempty"` // 只读编号；已删或无权看就空着
}

// WeldDemoResult 是演示焊次写入结果。
type WeldDemoResult struct {
	Created int `json:"created"` // 本轮新写入条数
	Total   int `json:"total"`   // 本厂演示焊次总数
}

// WeldRunQuery 是下钻每次起停的查询窗。
type WeldRunQuery struct {
	From        *time.Time // 发生时间起，含
	To          *time.Time // 发生时间止，不含
	PersonID    *uuid.UUID // 当时登录人
	ProjectID   *uuid.UUID // 工程身份
	NoProject   bool       // 只取没带工程身份的，有名字没身份的也算
	ProjectName string     // 当时工程名，取汇总行里显示的那个；空表示不裁
	OrgUnitID   *uuid.UUID // 人现在的所属组织
	DirectOnly  bool       // 只取厂直属
	Day         *time.Time // 本厂时区日历日，只取年月日
	Limit       int        // 每页条数；0 取默认，超上限按上限
	Offset      int        // 跳过前几条
}

// WeldRunPage 是下钻一页明细，带同条件下的总条数和合计。
type WeldRunPage struct {
	Items       []WeldRunRow `json:"items"`       // 本页起停，新的在前
	Total       int64        `json:"total"`       // 同条件总条数
	LengthMM    int64        `json:"lengthMm"`    // 同条件焊长合计毫米，已封顶
	DurationSec int64        `json:"durationSec"` // 同条件时长合计秒，已封顶
}

// AuthorizeWeldFlush 汇聚前核对会话；不通过就留汇聚拒绝审计。
// HTTP 读大正文前先调它，匿名被挡时审计口径不丢。
func (s *Stats) AuthorizeWeldFlush(ctx context.Context, token string) (Account, error) {
	// 先确认会话仍有效且还握着角色，角色全收回的人不再上报焊次
	acc, err := s.requirePadActor(ctx, token)
	// 会话无效或账号已停用，拒绝继续
	if err != nil {
		// 记下汇聚焊次被拒绝，写失败不改变结果
		_ = s.audit(ctx, nil, nil, "flush_weld_facts", "batch", audit.Deny)
		return Account{}, err
	}
	return acc, nil
}

// FlushWeldFacts 把本机待发写入厂库；发送人不必等于创建人。
func (s *Stats) FlushWeldFacts(ctx context.Context, token string, items []WeldFact) (WeldFlushResult, error) {
	// 先确认会话仍有效，不通过已留汇聚拒绝审计
	acc, err := s.AuthorizeWeldFlush(ctx, token)
	// 会话无效或账号已停用，拒绝继续
	if err != nil {
		return WeldFlushResult{}, err
	}
	// 先备好收下和拒绝两栏，失败的条仍留本机
	out := WeldFlushResult{Accepted: []uuid.UUID{}, Rejected: []WeldReject{}}
	// 本批焊完时间最超前厂端钟的一条，只用来记监控告警
	var aheadMax time.Duration
	// 记下最超前的那条，告警里带它的焊次 ID
	var aheadItem WeldFact
	// 逐条待发或清单处理，失败的留下次
	for _, item := range items {
		// 身份不齐则拒绝这条，避免写下没有归属的记录
		if item.ID == uuid.Nil || item.CreatorID == uuid.Nil {
			// 取出失败原因放进拒绝行，不含口令
			out.Rejected = append(out.Rejected, WeldReject{ID: item.ID, Error: domain.ErrNotFound.Error()})
			continue
		}
		// 焊长或时长为负、超出单条上限，或作业类型不认识，拒绝这条
		if !store.ValidWeldAmounts(item.LengthMM, item.DurationSec) || !store.ValidWeldKind(item.WeldKind) {
			// 取出失败原因放进拒绝行，不含口令
			out.Rejected = append(out.Rejected, WeldReject{ID: item.ID, Error: domain.ErrForbidden.Error()})
			continue
		}
		// 工程修订或工艺清单不合规，拒绝这条；工艺认不认识不看，已删的也照收
		if !store.ValidWeldProcesses(item.ProjectRevision, item.Processes) {
			// 取出失败原因放进拒绝行，本机留着
			out.Rejected = append(out.Rejected, WeldReject{ID: item.ID, Error: domain.ErrForbidden.Error()})
			continue
		}
		// 工程名去首尾空白后仍超长，拒绝这条，免得 WAN 整批拒收
		if !store.ValidWeldProjectName(item.ProjectName) {
			// 取出失败原因放进拒绝行，本机留着等改名
			out.Rejected = append(out.Rejected, WeldReject{ID: item.ID, Error: domain.ErrInvalidName.Error()})
			continue
		}
		// 焊完时间比厂端钟超前太多只记下来做监控，焊次照常收下、照常汇聚
		if d := item.OccurredAt.Sub(time.Now()); d > weldClockWarnSkew && d > aheadMax {
			// 一批只记最大的那条，免得一批几百条刷屏
			aheadMax, aheadItem = d, item
		}
		// 焊长和时长都是零则拒绝，空跑不算一次焊
		if item.LengthMM == 0 && item.DurationSec == 0 {
			// 取出失败原因放进拒绝行，不含口令
			out.Rejected = append(out.Rejected, WeldReject{ID: item.ID, Error: domain.ErrForbidden.Error()})
			continue
		}
		// 创建人必须是本厂人员；只绑人，示教器报的组织不收，组织按人现在的所属组织算。
		if _, err := s.store.MergeWeldFact(ctx, item); err != nil {
			// 业务错误给原话，库错只进日志，拒绝行不带库原文
			out.Rejected = append(out.Rejected, WeldReject{ID: item.ID, Error: rejectReason(err)})
			continue
		}
		// 把这一条收进结果，漏了清单就不齐
		out.Accepted = append(out.Accepted, item.ID)
	}
	// 示教器钟比厂端钟超前过阈值，记一条告警供监控；不改焊次、不影响报表和登录
	if aheadMax > 0 {
		// 当时 Client 可能没匹配上，空着记空串
		client := ""
		// 匹配上了才取身份
		if aheadItem.ClientID != nil {
			// 取 Client ID 文本写进告警
			client = aheadItem.ClientID.String()
		}
		// 带上账号、示教器和偏差秒数，便于查设备异常或人为改钟
		slog.Warn("pad clock ahead of factory clock",
			"accountId", acc.ID, "loginName", acc.LoginName,
			"clientId", client, "deviceSerial", acc.AppDeviceSerial, "clientName", acc.AppClientName,
			"weldId", aheadItem.ID, "skewSeconds", int64(aheadMax/time.Second))
	}
	// 有新收下的焊次，厂库汇总就变了
	if len(out.Accepted) > 0 {
		// 只发信号由后台串行上送，平板不必等 WAN 回包
		s.RequestWANPush()
	}
	// 汇聚焊次成功后记审计，再把结果交回
	return out, s.audit(ctx, &acc.ID, nil, "flush_weld_facts", "batch", audit.Allow)
}

// MyWeldStats 回当前登录人合计、按工程和最近焊次。
func (s *Stats) MyWeldStats(ctx context.Context, token string) (PadWeldStats, error) {
	// 先确认会话仍有效，过期或停用直接拒绝
	acc, err := s.RequireActive(ctx, token)
	// 会话无效或账号已停用，拒绝继续
	if err != nil {
		// 记下查看本人焊次被拒绝，写失败不改变结果
		_ = s.audit(ctx, nil, nil, "my_weld_stats", "self", audit.Deny)
		return PadWeldStats{}, err
	}
	// 按创建人合计焊长和时长
	tot, err := s.store.WeldTotalsByCreator(ctx, acc.ID)
	// 合计读失败则个人报表中止
	if err != nil {
		// 记下查看本人焊次被拒绝，写失败不改变结果
		_ = s.audit(ctx, &acc.ID, nil, "my_weld_stats", acc.ID.String(), audit.Deny)
		return PadWeldStats{}, err
	}
	// 按创建人列出工程合计
	projects, err := s.store.ListWeldProjectsByCreator(ctx, acc.ID)
	// 工程合计读失败则个人报表中止
	if err != nil {
		// 记下查看本人焊次被拒绝，写失败不改变结果
		_ = s.audit(ctx, &acc.ID, nil, "my_weld_stats", acc.ID.String(), audit.Deny)
		return PadWeldStats{}, err
	}
	// 另拷操作者再取址，审计指向这次的人
	who := acc.ID
	// 按时间窗取出焊事实
	recent, err := s.store.ListWeldFacts(ctx, store.WeldFactFilter{CreatorID: &who, Limit: padRecentLimit})
	// 事实读失败则报表中止
	if err != nil {
		// 记下查看本人焊次被拒绝，写失败不改变结果
		_ = s.audit(ctx, &acc.ID, nil, "my_weld_stats", acc.ID.String(), audit.Deny)
		return PadWeldStats{}, err
	}
	// 用当前有效分配钉路径，没有则厂直属
	work, err := s.personWorkSnap(ctx, acc.ID)
	// 路径钉不住则这条焊次拒绝
	if err != nil {
		// 记下查看本人焊次被拒绝，写失败不改变结果
		_ = s.audit(ctx, &acc.ID, nil, "my_weld_stats", acc.ID.String(), audit.Deny)
		return PadWeldStats{}, err
	}
	// 先备好本人合计、分工程和最近焊次
	out := PadWeldStats{
		LengthMM: tot.LengthMM, DurationSec: tot.DurationSec, RunCount: tot.RunCount, Work: work,
		Projects: make([]PadProjectStat, 0, len(projects)),
		Recent:   make([]PadWeldRun, 0, len(recent)),
	}
	// 逐条处理，某一条失败不把整批悄悄算成功
	for _, p := range projects {
		// 把这一条收进结果，漏了清单就不齐
		out.Projects = append(out.Projects, PadProjectStat{
			ProjectID: p.ProjectID, ProjectName: p.ProjectName,
			RunCount: p.RunCount, LengthMM: p.LengthMM, DurationSec: p.DurationSec,
		})
	}
	// 逐条处理，某一条失败不把整批悄悄算成功
	for _, r := range recent {
		// 把这一条收进结果，漏了清单就不齐
		out.Recent = append(out.Recent, PadWeldRun{
			ID: r.ID, ProjectID: r.ProjectID, ProjectName: store.ProjectLabel(r.ProjectName),
			WeldKind: r.WeldKind, LengthMM: r.LengthMM, DurationSec: r.DurationSec,
			OccurredAt: r.OccurredAt.UTC().Format(time.RFC3339),
		})
	}
	// 查看本人焊次成功后记审计，再把结果交回
	return out, s.audit(ctx, &acc.ID, nil, "my_weld_stats", acc.ID.String(), audit.Allow)
}

// ListWeldReport 按维度归集调用方能看的事实；q 和下钻同一口径，只会在能看的范围里再收窄，分页不看；按日维在 loc 时区切日，空按 UTC。
func (s *Stats) ListWeldReport(ctx context.Context, token, group string, q WeldRunQuery, loc *time.Location) ([]WeldReportRow, error) {
	// 先确认会话仍有效，过期或停用直接拒绝
	acc, err := s.RequireActive(ctx, token)
	// 会话无效或账号已停用，拒绝继续
	if err != nil {
		// 记下查看焊报表被拒绝，写失败不改变结果
		_ = s.audit(ctx, nil, nil, "list_weld_report", "report", audit.Deny)
		return nil, err
	}
	// 维度不认识则拒绝这次报表
	if !validWeldGroup(group) {
		// 记下查看焊报表被拒绝，写失败不改变结果
		_ = s.audit(ctx, &acc.ID, nil, "list_weld_report", group, audit.Deny)
		return nil, domain.ErrForbidden
	}
	// 每个请求只读一次角色，算出能看的范围
	scope, err := s.weldScope(ctx, acc)
	// 角色或子树读失败就拒绝，不当成看不到
	if err != nil {
		// 记下查看焊报表被拒绝，写失败不改变结果
		_ = s.audit(ctx, &acc.ID, nil, "list_weld_report", "report", audit.Deny)
		return nil, err
	}
	// 在库里按维度归集，筛选和范围一起拼进条件，日期按调用方时区切
	agg, err := s.store.ListWeldReport(ctx, weldRunFilter(q, scope), group, loc)
	// 汇总查询失败则报表中止
	if err != nil {
		// 记下查看焊报表被拒绝，写失败不改变结果
		_ = s.audit(ctx, &acc.ID, nil, "list_weld_report", "report", audit.Deny)
		return nil, err
	}
	// 按条数决定是空、超限还是继续
	out := make([]WeldReportRow, 0, len(agg))
	// 组织路径按当前树补，同一节点只走一次
	paths := s.newOrgPaths()
	// 逐条处理，某一条失败不把整批悄悄算成功
	for _, row := range agg {
		// 组装报表一行，看不到的人不会进这里
		item := WeldReportRow{
			LoginName: row.LoginName, DisplayName: row.DisplayName,
			OrgUnitID: row.OrgUnitID, OrgPath: paths.of(ctx, row.OrgUnitID),
			ProjectID: row.ProjectID, ProjectName: row.ProjectName,
			LengthMM: row.LengthMM, DurationSec: row.DurationSec, RunCount: row.RunCount,
		}
		// 不是创建人则个人级拒绝，或改看授权
		if row.CreatorID != uuid.Nil {
			// 另拷一份身份再取址，避免下一轮把指针改掉
			id := row.CreatorID
			// 报表行带上创建人，没有人则留空
			item.PersonID = &id
		}
		// 没有日期的汇总行不送出
		if !row.Day.IsZero() {
			// 按切日时区收成日期文本，不再转回 UTC
			item.Day = row.Day.Format("2006-01-02")
		}
		// 把这一条收进结果，漏了清单就不齐
		out = append(out, item)
	}
	// 查看焊报表成功后记审计，再把结果交回
	return out, s.audit(ctx, &acc.ID, nil, "list_weld_report", group, audit.Allow)
}

// weldRunFilter 把筛选条件和可见范围收成库里的查询窗，分组表和下钻共用，免得两边口径不一；分页由下钻另填。
func weldRunFilter(q WeldRunQuery, scope *store.WeldScope) store.WeldFactFilter {
	return store.WeldFactFilter{
		From: q.From, To: q.To, CreatorID: q.PersonID, ProjectID: q.ProjectID,
		NoProject: q.NoProject, ProjectName: q.ProjectName, OrgUnitID: q.OrgUnitID, DirectOnly: q.DirectOnly, Day: q.Day,
		Scope: scope,
	}
}

// ListWeldRuns 分页列出调用方能看的每次起停，带同条件的总条数和合计。
func (s *Stats) ListWeldRuns(ctx context.Context, token string, q WeldRunQuery) (WeldRunPage, error) {
	// 先确认会话仍有效，过期或停用直接拒绝
	acc, err := s.RequireActive(ctx, token)
	// 会话无效或账号已停用，拒绝继续
	if err != nil {
		// 记下查看每次起停被拒绝，写失败不改变结果
		_ = s.audit(ctx, nil, nil, "list_weld_runs", "runs", audit.Deny)
		return WeldRunPage{}, err
	}
	// 每个请求只读一次角色，算出能看的范围
	scope, err := s.weldScope(ctx, acc)
	// 角色或子树读失败就拒绝，不当成看不到
	if err != nil {
		// 记下查看每次起停被拒绝，写失败不改变结果
		_ = s.audit(ctx, &acc.ID, nil, "list_weld_runs", "runs", audit.Deny)
		return WeldRunPage{}, err
	}
	// 下钻条件和可见范围收成同一个查询窗，明细和合计共用
	filter := weldRunFilter(q, scope)
	// 合计不受分页影响，按同一窗在库里算
	tot, err := s.store.WeldFactTotals(ctx, filter)
	// 合计读失败则下钻中止
	if err != nil {
		// 记下查看每次起停被拒绝，写失败不改变结果
		_ = s.audit(ctx, &acc.ID, nil, "list_weld_runs", "runs", audit.Deny)
		return WeldRunPage{}, err
	}
	// 条数按默认和上限收住，再按页取明细
	filter.Limit, filter.Offset = weldRunsPage(q.Limit, q.Offset)
	// 按页取出明细，新的在前
	facts, err := s.store.ListWeldFacts(ctx, filter)
	// 明细读失败则下钻中止
	if err != nil {
		// 记下查看每次起停被拒绝，写失败不改变结果
		_ = s.audit(ctx, &acc.ID, nil, "list_weld_runs", "runs", audit.Deny)
		return WeldRunPage{}, err
	}
	// 先备好合计，本页明细后面逐条放
	out := WeldRunPage{
		Items: make([]WeldRunRow, 0, len(facts)),
		Total: tot.RunCount, LengthMM: tot.LengthMM, DurationSec: tot.DurationSec,
	}
	// 组织路径按当前树补，同一节点只走一次
	paths := s.newOrgPaths()
	// 工艺名按当前资产补，同一条只查一次
	labels := map[uuid.UUID]weldProcessLabel{}
	// 逐条收成下钻行，范围已在库里裁过
	for _, f := range facts {
		// 把这一条收进结果，漏了清单就不齐
		out.Items = append(out.Items, WeldRunRow{
			ID: f.ID, PersonID: f.CreatorID, LoginName: f.LoginName, DisplayName: f.DisplayName,
			OrgUnitID: f.OrgUnitID, OrgPath: paths.of(ctx, f.OrgUnitID), ProjectID: f.ProjectID,
			ProjectName: store.ProjectLabel(f.ProjectName), WeldKind: f.WeldKind,
			LengthMM: f.LengthMM, DurationSec: f.DurationSec,
			OccurredAt:      f.OccurredAt.UTC().Format(time.RFC3339),
			ProjectRevision: f.ProjectRevision,
			Processes:       s.weldRunProcesses(ctx, acc, f.Processes, labels),
		})
	}
	// 查看每次起停成功后记审计，再把结果交回
	return out, s.audit(ctx, &acc.ID, nil, "list_weld_runs", "runs", audit.Allow)
}

// weldProcessLabel 是一条工艺现在能给调用方看的名字和编号。
type weldProcessLabel struct {
	name string // 显示名
	code string // 只读编号
}

// weldRunProcesses 把焊次记的工艺清单收成下钻行，名字和编号按当前资产补；已删或无权看的只留身份、修订和摘要。
func (s *Stats) weldRunProcesses(ctx context.Context, acc Account, uses []store.WeldProcessUse, labels map[uuid.UUID]weldProcessLabel) []WeldRunProcess {
	// 没记到就不带这一项，旧焊次回包不变。
	if len(uses) == 0 {
		return nil
	}
	// 按条数备好结果，顺序和焊次记的一样。
	out := make([]WeldRunProcess, 0, len(uses))
	// 逐条补名字。
	for _, u := range uses {
		// 这一页已经查过的直接用。
		label, ok := labels[u.ProcessID]
		// 没查过才去读元数据，读不到当没有名字。
		if !ok {
			// 只读元数据，不解正文。
			label = s.weldProcessLabelOf(ctx, acc, u.ProcessID)
			// 记下来，这一页同一条不再查。
			labels[u.ProcessID] = label
		}
		// 收进结果，参数值从来不在这里。
		out = append(out, WeldRunProcess{ProcessID: u.ProcessID, Revision: u.Revision, Digest: u.Digest, Name: label.name, Code: label.code})
	}
	return out
}

// weldProcessLabelOf 读一条工艺的名字和编号；原件没有再看已收副本，别人的个人工艺不给名字。
func (s *Stats) weldProcessLabelOf(ctx context.Context, acc Account, id uuid.UUID) weldProcessLabel {
	// 本厂原件优先，只读元数据。
	a, err := s.store.GovernedAssetMetaByID(ctx, id)
	// 本厂没有就看已收的平台副本。
	if err != nil {
		// 取最高修订的副本元数据，云端已删的也认。
		r, rerr := s.store.HighestReplicaMeta(ctx, id)
		// 副本也没有就只留身份。
		if rerr != nil {
			return weldProcessLabel{}
		}
		return weldProcessLabel{name: r.Name, code: r.Code}
	}
	// 个人工艺名字和列表同一口径：只给创建人和超管。
	if s.canViewAssetMeta(ctx, acc, a) != nil {
		return weldProcessLabel{}
	}
	return weldProcessLabel{name: a.Name, code: a.Code}
}

// SeedWeldDemo 开发版开关打开时，超管写入固定身份的演示焊次，已有则跳过；开关关着回找不到。
func (s *Stats) SeedWeldDemo(ctx context.Context, token string) (WeldDemoResult, error) {
	// 生产没开演示数据就当没有这个入口，假焊次一条都不写
	if !s.demoEnabled.Load() {
		// 记下写入演示焊次被拒绝，写失败不改变结果
		_ = s.audit(ctx, nil, nil, "seed_weld_demo", "demo", audit.Deny)
		return WeldDemoResult{}, domain.ErrNotFound
	}
	// 先确认会话仍有效，过期或停用直接拒绝
	acc, err := s.RequireActive(ctx, token)
	// 会话无效或账号已停用，拒绝继续
	if err != nil {
		// 记下写入演示焊次被拒绝，写失败不改变结果
		_ = s.audit(ctx, nil, nil, "seed_weld_demo", "demo", audit.Deny)
		return WeldDemoResult{}, err
	}
	// 只取当前有效角色，收回的不参与
	grants, err := s.grantsOf(ctx, acc.ID)
	// 角色读失败就无法判定，拒绝放行
	if err != nil {
		// 记下写入演示焊次被拒绝，写失败不改变结果
		_ = s.audit(ctx, &acc.ID, nil, "seed_weld_demo", "demo", audit.Deny)
		return WeldDemoResult{}, err
	}
	// 持有厂级超管则盖住全厂，不必再查子树
	if !isFactorySA(grants) {
		// 记下写入演示焊次被拒绝，写失败不改变结果
		_ = s.audit(ctx, &acc.ID, nil, "seed_weld_demo", "demo", audit.Deny)
		return WeldDemoResult{}, domain.ErrForbidden
	}
	// 列出本厂人员，不含口令和激活码
	people, err := s.store.ListPeople(ctx)
	// 人员列表读失败，名册不交残缺
	if err != nil {
		return WeldDemoResult{}, err
	}
	// 按条数决定是空、超限还是继续
	active := make([]Person, 0, len(people))
	// 逐个人员收进名册，并标在线和最近设备
	for _, p := range people {
		// 已经有效则不必再激活，直接交回账号
		if p.Status == StatusActive {
			// 把这一条收进结果，漏了清单就不齐
			active = append(active, p)
		}
	}
	// 没有有效分配则改走厂直属或拒绝
	if len(active) == 0 {
		// 记下写入演示焊次被拒绝，写失败不改变结果
		_ = s.audit(ctx, &acc.ID, nil, "seed_weld_demo", "demo", audit.Deny)
		return WeldDemoResult{}, domain.ErrNotFound
	}
	// 取出本厂稳定身份，封包和审计都要用
	fid := s.store.FactoryID()
	// 同一厂重复写入仍是原来的身份
	first := weldDemoID(fid, 0)
	// 没有错误才采用这次结果，失败另走拒绝
	if _, err := s.store.WeldFactByID(ctx, first); err == nil {
		// 演示数据已在，也请后台补送一次，不在这里等 WAN
		s.RequestWANPush()
		// 写入演示焊次成功后记审计，再把结果交回
		return WeldDemoResult{Created: 0, Total: weldDemoCount}, s.audit(ctx, &acc.ID, nil, "seed_weld_demo", "demo", audit.Allow)
		// 不是没有记录，读取真失败必须停住
	} else if !errors.Is(err, domain.ErrNotFound) {
		return WeldDemoResult{}, err
	}
	// 演示工程名只用于报表展示，不要求库里真有
	projNames := []string{"单层-舷侧分段", "多层-箱体", "T排-对接"}
	// 演示按单层、多层、T排三种摊开
	kinds := []string{store.WeldKindSingle, store.WeldKindMultilayer, store.WeldKindTBar}
	// 统一到协调世界时再比较或签名
	now := time.Now().UTC()
	// 记下这次新写了几条，已有的不算
	created := 0
	// 按固定次数写下演示数据，已有身份则跳过
	for i := 0; i < weldDemoCount; i++ {
		// 按条数决定是空、超限还是继续
		who := active[i%len(active)]
		// 按条数决定是空、超限还是继续
		pi := i % len(projNames)
		// 演示工程身份，不要求库里真有该工程
		pid := weldDemoProjectID(fid, pi)
		// 组装一条演示焊次，身份稳定可重复写
		item := WeldFact{
			ID: weldDemoID(fid, i), CreatorID: who.ID,
			ProjectID: &pid, ProjectName: projNames[pi], WeldKind: kinds[pi],
			LengthMM: 800 + int64((i%12)*150), DurationSec: 40 + int64((i%9)*15),
			OccurredAt: now.Add(-time.Duration(i) * 11 * time.Hour),
		}
		// 写入失败则这一条留下次再试
		if _, err := s.store.MergeWeldFact(ctx, item); err != nil {
			// 记下写入演示焊次被拒绝，写失败不改变结果
			_ = s.audit(ctx, &acc.ID, nil, "seed_weld_demo", "demo", audit.Deny)
			return WeldDemoResult{}, err
		}
		// 这条是新写的，计数加一
		created++
	}
	// 演示焊次已落库，发信号由后台串行上送
	s.RequestWANPush()
	// 写入演示焊次成功后记审计，再把结果交回
	return WeldDemoResult{Created: created, Total: weldDemoCount}, s.audit(ctx, &acc.ID, nil, "seed_weld_demo", "demo", audit.Allow)
}

// personWorkSnap 给示教器看这个人现在的所属组织；没有则厂直属。焊事实不再带组织。
func (s *kernel) personWorkSnap(ctx context.Context, personID uuid.UUID) (PadWorkSnap, error) {
	// 组织跟人走，取此人现在的所属组织
	unit, path, err := s.personOrgSnap(ctx, personID)
	// 组织读失败，交不出工作位置
	if err != nil {
		return PadWorkSnap{}, err
	}
	return PadWorkSnap{Direct: unit == nil, OrgUnitID: unit, OrgPath: path}, nil
}

// weldScope 算焊事实可见范围：超管和管理员看全厂，其余只看本人。
func (s *kernel) weldScope(ctx context.Context, acc Account) (*store.WeldScope, error) {
	// 有报表只读权就看全厂
	if err := s.can(ctx, acc, permView); err == nil {
		return nil, nil
		// 不是权限不够的错误要交回，不当成看不到
	} else if !errors.Is(err, domain.ErrForbidden) {
		return nil, err
	}
	// 其余只看本人
	return &store.WeldScope{SelfID: acc.ID}, nil
}

// orgPaths 按当前组织树给节点补路径，同一节点只走一次。
type orgPaths struct {
	k    *kernel                  // 读组织树用
	seen map[uuid.UUID][]PathNode // 已走过的节点路径
}

// newOrgPaths 备好一张空的路径缓存。
func (s *kernel) newOrgPaths() *orgPaths {
	// 交回空缓存，按需填
	return &orgPaths{k: s, seen: map[uuid.UUID][]PathNode{}}
}

// of 交出节点当前路径；厂直属或节点读不到交空路径。
func (o *orgPaths) of(ctx context.Context, unit *uuid.UUID) []PathNode {
	// 厂直属没有路径
	if unit == nil {
		return []PathNode{}
	}
	// 走过的直接交回
	if p, ok := o.seen[*unit]; ok {
		return p
	}
	// 按当前树走出路径
	p, err := o.k.store.PathSnapshot(ctx, *unit)
	// 节点读不到当空路径，不让整张报表失败
	if err != nil {
		// 空路径也记下，免得反复读
		p = []PathNode{}
	}
	// 记进缓存
	o.seen[*unit] = p
	return p
}

// weldRunsPage 收住下钻分页参数：条数不给按默认，超上限按上限，负跳过当零。
func weldRunsPage(limit, offset int) (int, int) {
	// 没给条数就按默认一页
	if limit <= 0 {
		// 取默认条数
		limit = weldRunsDefaultLimit
	}
	// 超过上限就按上限，免得一次拖满库
	if limit > weldRunsMaxLimit {
		// 收到上限
		limit = weldRunsMaxLimit
	}
	// 跳过条数为负就从头取
	if offset < 0 {
		// 从第一条开始
		offset = 0
	}
	return limit, offset
}

// RequestWANPush 发「焊汇总已变」信号；已有没取走的就合并，调用方不阻塞。
func (s *Stats) RequestWANPush() {
	// 信号格空着才放，满了说明后台还会再推一次
	select {
	// 放进信号，后台循环醒来重读库再推
	case s.weldDirty <- struct{}{}:
	// 已有信号在等，这次并进去不再重复
	default:
	}
}

// SetWANPushBackoff 调后台上送的退避起点和封顶；测试调小，须在起循环前设。
func (s *Stats) SetWANPushBackoff(first, ceiling time.Duration) {
	// 记下第一次失败后等多久
	s.wanRetryMin = first
	// 记下退避最多等多久
	s.wanRetryMax = ceiling
}

// RunWANPush 后台串行上送焊汇总：一次只推一批，推送中来的信号合并成下一批；ctx 取消就退出。
func (s *Stats) RunWANPush(ctx context.Context) {
	// 一直等信号，直到这家厂关库或进程退出
	for {
		// 等「已变」信号或退出，没有变化就不推
		select {
		// 取消了就退出，关库方在等这里
		case <-ctx.Done():
			return
		// 汇总变了，往下推一批
		case <-s.weldDirty:
		}
		// 每批从退避起点开始，连续失败才加倍
		wait := s.wanRetryMin
		// 这一批还能因签名被拒补推几次，刚起进程时钟还没校正会撞上
		signLeft := wanPushSignRetries
		// 推这一批，可恢复的失败退避后重读再推
		for {
			// 重读本厂库并上送全量汇总
			err := s.PushWANSummaries(ctx)
			// 推送途中已取消就退出，不再重试
			if ctx.Err() != nil {
				return
			}
			// 推成功了就回去等下一个信号
			if err == nil {
				break
			}
			// 先按错误种类看值不值得重试
			retry := weldPushRetryable(err)
			// 签名被拒多半是钟偏，被拒的回包已按 Date 校正时差，还有名额就再签再推
			if !retry && errors.Is(err, domain.ErrWANSignatureRejected) && signLeft > 0 {
				// 用掉一次补推名额，用完再被拒就当业务拒绝
				signLeft--
				// 这次按可恢复处理，退避后重推
				retry = true
			}
			// 业务拒绝、没有钥或厂已注销，重试也没用
			if !retry {
				// 只记一次告警，等下一个信号再推
				applog.Repeat("weld-push-rejected:"+s.store.FactoryID().String(), "push weld summaries rejected", err, "factory", s.store.FactoryID())
				break
			}
			// 记下这次没推上，退避后再推
			applog.Repeat("weld-push-retry:"+s.store.FactoryID().String(), "push weld summaries, will retry", err, "factory", s.store.FactoryID(), "wait", wait)
			// 等到退避结束或取消
			select {
			// 取消了就退出，不再重试
			case <-ctx.Done():
				return
			// 退避到点再推，免得断网时打满
			case <-time.After(wait):
			}
			// 下次失败等得更久，但不超过封顶
			wait = min(wait*2, s.wanRetryMax)
			// 重推会重读库，攒下的信号已被这次盖住
			select {
			// 收掉攒下的信号，免得推完又空推一遍
			case <-s.weldDirty:
			// 没有攒下的信号就直接重推
			default:
			}
		}
	}
}

// weldPushRetryable 只有连不上 WAN 和读本厂库失败才值得退避重试。
func weldPushRetryable(err error) bool {
	// 网络失败、5xx 和本厂库读失败可恢复，其它都是拒绝
	return errors.Is(err, domain.ErrWANUnreachable) || errors.Is(err, errWeldLocalRead)
}

// PushWANSummaries 把本厂焊事实收成无人员组织的汇总交给 WAN；工程名按 WAN 口径规范，同键合并封顶。
func (s *Stats) PushWANSummaries(ctx context.Context) error {
	// 没有上送或下行通道则只在厂内记账
	if s.wanWeld == nil {
		return nil
	}
	// 取出待上送的无人员汇总
	rows, err := s.store.ListWeldWANSummaries(ctx)
	// 汇总读失败则不上送残缺，标成读本厂库失败好让后台重试
	if err != nil {
		// 套上本厂读失败的标记再交回，原错误仍留在链里。
		return fmt.Errorf("%w: %w", errWeldLocalRead, err)
	}
	// 按条数预留，规范名字后同键合并只会更少
	out := make([]WeldWANSummary, 0, len(rows))
	// 记下日、工程名、模式在结果里的位置，同键并到一行
	at := make(map[[3]string]int, len(rows))
	// 逐行规范工程名，同键的行合并，免得 WAN 撞键拒收
	for _, r := range rows {
		// 按 WAN 口径规范工程名，只差首尾空白的并成一个
		name := wanProjectName(r.ProjectName)
		// 日、工程名、模式三者一样才算同一粒
		key := [3]string{r.Day, name, r.WeldKind}
		// 这一粒已经有了就把合计加上去
		if i, ok := at[key]; ok {
			// 次数饱和相加，超过 int64 就封顶
			out[i].RunCount = satAdd(out[i].RunCount, r.RunCount)
			// 焊长饱和相加，超过 int64 就封顶
			out[i].LengthMM = satAdd(out[i].LengthMM, r.LengthMM)
			// 时长饱和相加，超过 int64 就封顶
			out[i].DurationSec = satAdd(out[i].DurationSec, r.DurationSec)
			continue
		}
		// 新的一粒，记下它在结果里的位置
		at[key] = len(out)
		// 把这一条收进结果，保持查询给的先后顺序
		out = append(out, WeldWANSummary{
			Day: r.Day, ProjectName: name, WeldKind: r.WeldKind,
			RunCount: r.RunCount, LengthMM: r.LengthMM, DurationSec: r.DurationSec,
		})
	}
	// 取出本厂稳定身份，封包和审计都要用，再交回调用方
	return s.wanWeld.PostWeldSummaries(ctx, s.store.FactoryID(), out)
}

// wanProjectName 按 WAN 口径规范工程名：去首尾空白，空归未关联，截到上限再去空白。
func wanProjectName(name string) string {
	// 先去首尾空白，制表符和全角空格一并去掉，和 WAN 一致
	name = strings.TrimSpace(name)
	// 去完是空的就归到未关联工程，不送空名
	if name == "" {
		return store.WeldUnsetProject
	}
	// 按字符拆开，截断时不切坏多字节字
	runes := []rune(name)
	// 超过上限就截到上限，WAN 不收更长的名字
	if len(runes) > store.WeldMaxProjectName {
		// 只留前面上限个字
		name = string(runes[:store.WeldMaxProjectName])
	}
	// 截断处可能正好是空白，再去一次
	return strings.TrimSpace(name)
}

// satAdd 饱和加法：越过 int64 上下限就封在边上，不回绕。
func satAdd(a, b int64) int64 {
	// 正数相加越过上限就封到上限
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	// 负数相加越过下限就封到下限
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	// 没越界就照常相加
	return a + b
}

// validWeldGroup 报表维度是否认识。
func validWeldGroup(group string) bool {
	// 只接受已知的报表维度
	switch group {
	// 这些维度认识，其它维度拒绝
	case "", store.WeldGroupPersonDay, store.WeldGroupPerson, store.WeldGroupProject, store.WeldGroupOrg, store.WeldGroupDay:
		return true
	// 不认识的报表维度直接拒绝
	default:
		return false
	}
}

// weldDemoID 本厂第 n 条演示焊次的稳定身份。
func weldDemoID(factoryID uuid.UUID, n int) uuid.UUID {
	// 拼审计用的短句，不含钥和扩展值，再交回调用方
	return uuid.NewSHA1(weldDemoNS, []byte(fmt.Sprintf("%s:%d", factoryID.String(), n)))
}

// weldDemoProjectID 演示工程身份，不要求库里真有该工程。
func weldDemoProjectID(factoryID uuid.UUID, n int) uuid.UUID {
	// 拼审计用的短句，不含钥和扩展值，再交回调用方
	return uuid.NewSHA1(weldDemoNS, []byte(fmt.Sprintf("%s:proj:%d", factoryID.String(), n)))
}
