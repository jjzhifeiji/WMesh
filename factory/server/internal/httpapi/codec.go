package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"wmesh/factory/internal/platform/domain"
)

var errInvalidID = errors.New("invalid id") // 路径或 JSON 里的 UUID 无法解析

// 批量操作一个都没给或超过上限。
var errBatchSize = errors.New("invalid batch size")

var errBodyTooLarge = errors.New("request body too large") // 正文超过本入口上限，回 413

// 正文上限：超了回 413，局域网匿名者撑不爆内存。
const (
	maxJSONBody     = 1 << 20  // 普通接口一兆，最大单份工程约 67KB
	maxBulkJSONBody = 32 << 20 // 焊事实和旧文件导入，验过令牌才按此读
	maxPadEventBody = 4 << 20  // 示教器使用事件，验过令牌才按此读
)

// 错误回包，只放可以展示给调用方的原因。
type errorBody struct {
	Error string `json:"error"` // 英文业务错误，前端再译
}

// 拒绝未知字段；正文按普通接口上限读。
func decodeJSON(r *http.Request, dst any) error {
	// 普通接口统一一兆上限，超了回 413。
	return decodeJSONLimit(r, dst, maxJSONBody)
}

// 按给定上限解码 JSON，拒绝未知字段；超限交回 MaxBytesError。
func decodeJSONLimit(r *http.Request, dst any, limit int64) error {
	// 多出来的字段直接拒绝，避免悄悄忽略。
	return decodeJSONWith(r, dst, limit, true)
}

// 按给定上限解码 JSON，多出来的字段略过；给新旧版本要互通的入口用。
func decodeJSONLoose(r *http.Request, dst any, limit int64) error {
	// 新版示教器多带的字段，老厂端略过照收。
	return decodeJSONWith(r, dst, limit, false)
}

// 限住正文大小再解码；strict 为真时拒绝未知字段。
func decodeJSONWith(r *http.Request, dst any, limit int64, strict bool) error {
	// 读完就关闭正文，避免连接一直被占。
	defer r.Body.Close()
	// 声明长度已超上限就一字节不读，直接拒绝。
	if r.ContentLength > limit {
		return &http.MaxBytesError{Limit: limit}
	}
	// 按文本对象读取正文，读到上限就停。
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, limit))
	// 严格的入口才拒绝未知字段。
	if strict {
		// 多出来的字段直接拒绝，避免悄悄忽略。
		dec.DisallowUnknownFields()
	}
	// 解进目标，失败就把原因交回调用方。
	return dec.Decode(dst)
}

// 读完正文直接扔掉，不进内存；最多读到上限，好让客户端收到干净回包。
func discardBody(r *http.Request, limit int64) {
	// 声明长度已超上限，读了也白读，留给服务器断开。
	if r.ContentLength > limit {
		return
	}
	// 边读边扔，读到上限就停，不占内存。
	_, _ = io.Copy(io.Discard, http.MaxBytesReader(nil, r.Body, limit))
}

// 取出会话令牌，不校验。
func bearer(r *http.Request) string {
	// 去掉令牌前缀，是否有效交给业务判断。
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}

// 边读边写出软件包流，支持 Range 续传；不整包进内存。
func writeStream(w http.ResponseWriter, r *http.Request, body io.ReadSeeker) {
	// 兜底清掉读截止；net/http 起后台读时已清过，ServeContent 不管它。
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	// 按安装包声明类型，也免得为猜类型多读一段再回头。
	w.Header().Set("Content-Type", "application/octet-stream")
	// 交给标准件处理整包、续传和越界。
	http.ServeContent(w, r, "client.apk", time.Time{}, body)
}

// 续传请求的起点不在零；没带或格式不对都不算续传。
func rangeResumes(header string) bool {
	// 只认字节单位的区间。
	spec, ok := strings.CutPrefix(strings.TrimSpace(header), "bytes=")
	// 没带或不是字节区间就不算续传。
	if !ok {
		return false
	}
	// 多段区间只看第一段的起点。
	first, _, _ := strings.Cut(spec, ",")
	// 拆出起点，没有横杠就不是合法区间。
	start, _, ok := strings.Cut(first, "-")
	// 不是合法区间就不算续传。
	if !ok {
		return false
	}
	// 去掉空白再看起点。
	start = strings.TrimSpace(start)
	// 只要末尾一段也是接着下，算续传。
	if start == "" {
		return true
	}
	// 起点收成整数，认不出就不算续传。
	n, err := strconv.ParseInt(start, 10, 64)
	return err == nil && n > 0
}

// 写出 JSON 响应。
func writeJSON(w http.ResponseWriter, code int, v any) {
	// 声明正文是文本对象，便于按字段解析。
	w.Header().Set("Content-Type", "application/json")
	// 先落下状态码，再写正文。
	w.WriteHeader(code)
	// 写成文本对象，失败也不再改状态码。
	_ = json.NewEncoder(w).Encode(v)
}

// 400 把解析错误回给前端；正文超限改回 413。
func writeBadRequest(w http.ResponseWriter, err error) {
	// 接住超限错误，解码时可能被包了一层。
	var tooLarge *http.MaxBytesError
	// 正文超限单独回 413，前端才知道是太大。
	if errors.As(err, &tooLarge) {
		// 只回约定句子，不带上限细节。
		writeJSON(w, http.StatusRequestEntityTooLarge, errorBody{Error: errBodyTooLarge.Error()})
		return
	}
	// 通过之后把结果回给调用方。
	writeJSON(w, http.StatusBadRequest, errorBody{Error: err.Error()})
}

// writeErr 只把业务错误原话给前端；5xx 细节只进日志，不出网。
func writeErr(w http.ResponseWriter, err error) {
	// 默认按正常返回，库探活失败再改。
	code := statusOf(err)
	// 先取出原因，内部错误再换成笼统话。
	msg := err.Error()
	// 不是预期则本测失败。
	if code == http.StatusInternalServerError {
		// 崩溃只记日志，响应里不带栈。
		slog.Error("request failed", "err", err)
		// 对外只说内部错误，细节留在日志里。
		msg = "internal error"
	}
	// 通过之后把结果回给调用方。
	writeJSON(w, code, errorBody{Error: msg})
}

// 把本侧业务错误映成 HTTP 状态；对不上的一律 500。
func statusOf(err error) int {
	// 按业务错误选择状态，对不上当内部故障。
	switch {
	// 未登录或凭证无效时回未授权。
	case errors.Is(err, domain.ErrUnauthorized), errors.Is(err, domain.ErrInvalidCredentials),
		errors.Is(err, domain.ErrAccountDisabled),
		errors.Is(err, domain.ErrInvalidActivation), errors.Is(err, domain.ErrSessionExpired),
		errors.Is(err, domain.ErrInvalidEnrollment):
		return http.StatusUnauthorized
	// 申请已处理或已过期，回冲突。
	case errors.Is(err, domain.ErrOnboardingClosed):
		return http.StatusConflict
	// 平台暂时不可达，回上游故障。
	case errors.Is(err, domain.ErrWANUnreachable):
		return http.StatusBadGateway
	// 激活码试得太勤，或 WAN 按来源限频，回请求过多，稍后再试。
	case errors.Is(err, domain.ErrTooManyAttempts), errors.Is(err, domain.ErrTooManyRequests):
		return http.StatusTooManyRequests
	// 无权，或动到最后一名超管，则回禁止。
	case errors.Is(err, domain.ErrForbidden), errors.Is(err, domain.ErrLastAdmin),
		errors.Is(err, domain.ErrInitialSAExists), errors.Is(err, domain.ErrFactoryDisabled),
		errors.Is(err, domain.ErrFactoryRetired), errors.Is(err, domain.ErrContentLeaseExpired):
		return http.StatusForbidden
	// 目标不存在时回找不到。
	case errors.Is(err, domain.ErrNotFound):
		return http.StatusNotFound
	// 重名、重复或仍被引用时回冲突。
	case errors.Is(err, domain.ErrWANAdminExists), errors.Is(err, domain.ErrLoginNameTaken),
		errors.Is(err, domain.ErrDuplicateRoleGrant), errors.Is(err, domain.ErrDuplicateSession),
		errors.Is(err, domain.ErrReferenced), errors.Is(err, domain.ErrRevisionConflict),
		errors.Is(err, domain.ErrSigningKeyExists), errors.Is(err, domain.ErrSoftwareInstallFailed),
		errors.Is(err, domain.ErrSoftwareApplying), errors.Is(err, domain.ErrWeldKindInUse),
		errors.Is(err, domain.ErrDeviceSerialTaken), errors.Is(err, domain.ErrDuplicateName),
		errors.Is(err, domain.ErrSessionClientMismatch):
		return http.StatusConflict
	// 修订过期、参数不合法、改密时当前密码不对或新密码太短，回非法请求而非 401 免得踢回登录页。
	case errors.Is(err, domain.ErrStaleRevision), errors.Is(err, domain.ErrBindingVoid),
		errors.Is(err, domain.ErrInvalidKey), errors.Is(err, domain.ErrClientKeyMismatch),
		errors.Is(err, domain.ErrInvalidName), errors.Is(err, domain.ErrInvalidGrantDays),
		errors.Is(err, domain.ErrDeviceSerialRequired), errors.Is(err, domain.ErrDeviceSerialMismatch),
		errors.Is(err, domain.ErrWrongCurrentPassword), errors.Is(err, domain.ErrWeakPassword),
		errors.Is(err, domain.ErrNameTooLong), isDomain(err), errors.Is(err, errInvalidID):
		return http.StatusBadRequest
	// 对不上的错误一律当成内部故障。
	default:
		return http.StatusInternalServerError
	}
}

// 校验类业务错误一律当 400，避免把约束原文当 500。
func isDomain(err error) bool {
	// 逐项对照校验错误，命中就不当内部故障。
	for _, t := range []error{
		// 这些都属于参数或依赖不合法，应按非法请求。
		domain.ErrCycle, domain.ErrWorkContext, domain.ErrInvalidRoleScope,
		domain.ErrDisabledOrgUnit, domain.ErrHasActiveChildren,
		domain.ErrIntegrity, domain.ErrAssetNotAvailable, domain.ErrAssetNotCopyable, domain.ErrAssetDependency,
		domain.ErrInvalidWeldKind, domain.ErrWeldKindMismatch, domain.ErrCornerSlotMismatch, domain.ErrProcessKindFixed,
		domain.ErrTemplateInvalid, domain.ErrProjectItemTemplate, domain.ErrAssetCodeMissing, domain.ErrAssetCodeConflict, domain.ErrOriginCodeExhausted,
	} {
		if errors.Is(err, t) {
			return true
		}
	}
	return false
}

// 空字符串当没传；非法 UUID 拒绝。
func parseOptUUID(p *string) (*uuid.UUID, error) {
	// 没传编号就当不筛选，不因此报错。
	if p == nil || *p == "" {
		return nil, nil
	}
	// 可选编号非法则拒绝，不能当成没传。
	id, err := uuid.Parse(*p)
	// 解析失败则拒绝，不用这个残缺的值继续。
	if err != nil {
		return nil, errInvalidID
	}
	return &id, nil
}
