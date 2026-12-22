package httpapi

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"wmesh/factory/internal/service"
)

// 新文件夹的名称，以及挂在哪个节点下。
type fsFolderReq struct {
	ParentID string `json:"parentId"` // 父文件夹
	Name     string `json:"name"`     // 显示名
}

// 文件夹要改成的显示名，身份不变。
type fsRenameReq struct {
	Name string `json:"name"` // 新显示名
}

// 要把节点挪到或复制到的父文件夹。
type fsMoveReq struct {
	ParentID string `json:"parentId"` // 新父文件夹
}

// 批量删除里的一项。
type fsBatchDeleteItem struct {
	NodeID   string `json:"nodeId"`   // 要删的节点身份；文件夹连同里面的一起删
	Expected int64  `json:"expected"` // 文件的期望修订；不带或文件夹不核
}

// 批量删除要删的目录节点。
type fsBatchDeleteReq struct {
	Items []fsBatchDeleteItem `json:"items"` // 要删的这一批
}

// 批量删除整体被拒时的回包：错误码之外带上占用项。
type fsBlockedBody struct {
	Error    string              `json:"error"`    // 英文业务错误，前端再译
	Blockers []service.FSBlocker `json:"blockers"` // 删不了的文件和占着它的工程，只带前一批
	Total    int                 `json:"total"`    // 占用项总数
}

// 挂本厂目录树。
func (h *Handler) mountFS(mux *http.ServeMux) {
	// 列出当前人能看见的目录，不含正文。
	mux.HandleFunc("GET /v1/factories/{id}/fs", h.listFS)
	// 新建文件夹，平台级副本树会拒绝。
	mux.HandleFunc("POST /v1/factories/{id}/fs/folders", h.createFSFolder)
	// 只改文件夹显示名，节点身份不变。
	mux.HandleFunc("POST /v1/factories/{id}/fs/{nodeId}/rename", h.renameFSNode)
	// 把节点挂到另一个文件夹下。
	mux.HandleFunc("POST /v1/factories/{id}/fs/{nodeId}/move", h.moveFSNode)
	// 删除文件夹或本厂原件，副本会拒绝。
	mux.HandleFunc("POST /v1/factories/{id}/fs/{nodeId}/delete", h.deleteFSNode)
	// 复制到可写目录，原来的那份不动。
	mux.HandleFunc("POST /v1/factories/{id}/fs/{nodeId}/copy", h.copyFSNode)
	// 批量删除，整批预检，有一个删不了就一个都不删。
	mux.HandleFunc("POST /v1/factories/{id}/fs/batch-delete", h.deleteFSNodes)
}

// 列出当前人能看见的目录，不含正文。
func (h *Handler) listFS(w http.ResponseWriter, r *http.Request) {
	// 列出当前人能看见的目录，不含正文。
	h.withFactory(w, r, func(svc *service.Service) {
		// 读取种类，空着表示不按种类限制。
		rows, err := svc.Assets.ListFS(r.Context(), bearer(r), r.URL.Query().Get("kind"))
		// 上一步没通过则停止，不把失败写成成功。
		if err != nil {
			// 把失败译成状态回给调用方，不写成功。
			writeErr(w, err)
			return
		}
		// 通过之后把结果回给调用方。
		writeJSON(w, http.StatusOK, rows)
	})
}

// 新建文件夹；平台级副本树拒绝。
func (h *Handler) createFSFolder(w http.ResponseWriter, r *http.Request) {
	// 新建文件夹；平台级副本树拒绝。
	h.withFactory(w, r, func(svc *service.Service) {
		// 承接文件夹名称和父节点。
		var req fsFolderReq
		// 正文无法解析则拒绝，不进入业务。
		if err := decodeJSON(r, &req); err != nil {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 目标文件夹必须合法，否则拒绝。
		parentID, err := uuid.Parse(req.ParentID)
		// 解析失败则拒绝，不用这个残缺的值继续。
		if err != nil {
			// 编号不合法，回非法请求并不进入业务。
			writeBadRequest(w, errInvalidID)
			return
		}
		// 新建文件夹，平台级副本上会拒绝。
		row, err := svc.Assets.CreateFSFolder(r.Context(), bearer(r), parentID, req.Name)
		// 上一步没通过则停止，不把失败写成成功。
		if err != nil {
			// 把失败译成状态回给调用方，不写成功。
			writeErr(w, err)
			return
		}
		// 创建成功，把新记录回给调用方。
		writeJSON(w, http.StatusCreated, row)
	})
}

// 改文件夹显示名。
func (h *Handler) renameFSNode(w http.ResponseWriter, r *http.Request) {
	// 只改文件夹显示名，节点身份不变。
	h.withFactory(w, r, func(svc *service.Service) {
		// 从路径取出目录节点，不是合法编号则拒绝。
		nodeID, err := parseNodeID(r)
		// 解析失败则拒绝，不用这个残缺的值继续。
		if err != nil {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 承接文件夹的新显示名。
		var req fsRenameReq
		// 正文无法解析则拒绝，不进入业务。
		if err := decodeJSON(r, &req); err != nil {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 只改文件夹显示名，节点身份不变。
		row, err := svc.Assets.RenameFSNode(r.Context(), bearer(r), nodeID, req.Name)
		// 上一步没通过则停止，不把失败写成成功。
		if err != nil {
			// 把失败译成状态回给调用方，不写成功。
			writeErr(w, err)
			return
		}
		// 通过之后把结果回给调用方。
		writeJSON(w, http.StatusOK, row)
	})
}

// 把节点挂到另一个文件夹。
func (h *Handler) moveFSNode(w http.ResponseWriter, r *http.Request) {
	// 把节点挂到另一个文件夹。
	h.withFactory(w, r, func(svc *service.Service) {
		// 从路径取出目录节点，不是合法编号则拒绝。
		nodeID, err := parseNodeID(r)
		// 解析失败则拒绝，不用这个残缺的值继续。
		if err != nil {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 承接要挪去的父文件夹。
		var req fsMoveReq
		// 正文无法解析则拒绝，不进入业务。
		if err := decodeJSON(r, &req); err != nil {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 目标文件夹必须合法，否则拒绝。
		parentID, err := uuid.Parse(req.ParentID)
		// 解析失败则拒绝，不用这个残缺的值继续。
		if err != nil {
			// 编号不合法，回非法请求并不进入业务。
			writeBadRequest(w, errInvalidID)
			return
		}
		// 把节点挂到另一个文件夹下面。
		row, err := svc.Assets.MoveFSNode(r.Context(), bearer(r), nodeID, parentID)
		// 上一步没通过则停止，不把失败写成成功。
		if err != nil {
			// 把失败译成状态回给调用方，不写成功。
			writeErr(w, err)
			return
		}
		// 通过之后把结果回给调用方。
		writeJSON(w, http.StatusOK, row)
	})
}

// 删文件夹或本厂原件；平台级副本拒绝。
func (h *Handler) deleteFSNode(w http.ResponseWriter, r *http.Request) {
	// 删文件夹或本厂原件；平台级副本拒绝。
	h.withFactory(w, r, func(svc *service.Service) {
		// 从路径取出目录节点，不是合法编号则拒绝。
		nodeID, err := parseNodeID(r)
		// 解析失败则拒绝，不用这个残缺的值继续。
		if err != nil {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 网页删文件可带期望修订；示教器和旧页面不带正文，照旧删
		var req expectedReq
		// 有正文才解析，空正文当没带修订
		if err := decodeJSON(r, &req); err != nil && !errors.Is(err, io.EOF) {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 被拒绝则停止，不继续写成功响应。
		if err := svc.Assets.DeleteFSNodeAt(r.Context(), bearer(r), nodeID, req.Expected); err != nil {
			// 把失败译成状态回给调用方，不写成功。
			writeErr(w, err)
			return
		}
		// 通过之后把结果回给调用方。
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
}

// 批量删文件夹或本厂原件；有文件仍被工程占着就整批拒绝并带回占用项。
func (h *Handler) deleteFSNodes(w http.ResponseWriter, r *http.Request) {
	// 批量删文件夹或本厂原件；平台级副本拒绝。
	h.withFactory(w, r, func(svc *service.Service) {
		// 承接要删的这一批。
		var req fsBatchDeleteReq
		// 正文无法解析则拒绝，不进入业务。
		if err := decodeJSON(r, &req); err != nil {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 一个都没给或给得太多，按非法请求拒绝。
		if len(req.Items) == 0 || len(req.Items) > service.MaxFSBatch {
			// 数量不合法，回非法请求并不进入业务。
			writeBadRequest(w, errBatchSize)
			return
		}
		// 按数量先备好容器。
		items := make([]service.FSDeleteItem, 0, len(req.Items))
		// 逐项解析节点身份。
		for _, it := range req.Items {
			// 目录编号必须合法，否则拒绝这次办理。
			id, err := uuid.Parse(it.NodeID)
			// 解析失败则拒绝，不用这个残缺的值继续。
			if err != nil {
				// 编号不合法，回非法请求并不进入业务。
				writeBadRequest(w, errInvalidID)
				return
			}
			// 收进要删的这一批。
			items = append(items, service.FSDeleteItem{NodeID: id, Expected: it.Expected})
		}
		// 整批删除，预检不过一个都不删。
		if err := svc.Assets.DeleteFSNodes(r.Context(), bearer(r), items); err != nil {
			// 准备认出占用项。
			var blocked *service.FSBlockedError
			// 被工程占着就带上占用项回冲突。
			if errors.As(err, &blocked) {
				// 把占用项回给调用方。
				writeJSON(w, http.StatusConflict, fsBlockedBody{Error: blocked.Error(), Blockers: blocked.Blockers, Total: blocked.Total})
				return
			}
			// 把失败译成状态回给调用方，不写成功。
			writeErr(w, err)
			return
		}
		// 通过之后把结果回给调用方。
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
}

// 复制文件夹或文件到可写目录；原件不动。
func (h *Handler) copyFSNode(w http.ResponseWriter, r *http.Request) {
	// 复制文件夹或文件到可写目录；原件不动。
	h.withFactory(w, r, func(svc *service.Service) {
		// 从路径取出目录节点，不是合法编号则拒绝。
		nodeID, err := parseNodeID(r)
		// 解析失败则拒绝，不用这个残缺的值继续。
		if err != nil {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 承接要挪去的父文件夹。
		var req fsMoveReq
		// 正文无法解析则拒绝，不进入业务。
		if err := decodeJSON(r, &req); err != nil {
			// 请求不合法，回非法请求并不进入业务。
			writeBadRequest(w, err)
			return
		}
		// 目标文件夹必须合法，否则拒绝。
		parentID, err := uuid.Parse(req.ParentID)
		// 解析失败则拒绝，不用这个残缺的值继续。
		if err != nil {
			// 编号不合法，回非法请求并不进入业务。
			writeBadRequest(w, errInvalidID)
			return
		}
		// 复制到可写目录，原来的那份保持不动。
		row, err := svc.Assets.CopyFSNode(r.Context(), bearer(r), nodeID, parentID)
		// 上一步没通过则停止，不把失败写成成功。
		if err != nil {
			// 把失败译成状态回给调用方，不写成功。
			writeErr(w, err)
			return
		}
		// 创建成功，把新记录回给调用方。
		writeJSON(w, http.StatusCreated, row)
	})
}

// parseNodeID 从路径取出目录节点身份。
func parseNodeID(r *http.Request) (uuid.UUID, error) {
	// 目录编号必须合法，否则拒绝这次办理。
	id, err := uuid.Parse(r.PathValue("nodeId"))
	// 解析失败则拒绝，不用这个残缺的值继续。
	if err != nil {
		return uuid.Nil, errInvalidID
	}
	return id, nil
}

// parseParentID 解析新建时要挂的父文件夹；空着就挂对应树根。
func parseParentID(parent string) (uuid.UUID, error) {
	// 没指定父级就挂树根，不算错。
	if strings.TrimSpace(parent) == "" {
		return uuid.Nil, nil
	}
	// 父文件夹编号必须合法，否则不建资产。
	id, err := uuid.Parse(parent)
	// 解析失败则拒绝，不用这个残缺的值继续。
	if err != nil {
		return uuid.Nil, errInvalidID
	}
	return id, nil
}
