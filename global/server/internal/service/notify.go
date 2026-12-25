package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"wmesh/global/internal/platform/domain"
	"wmesh/global/internal/platform/nodekey"
)

const mqttProofSkew = 300 // CONNECT/HTTPS 签名允许的秒差

// CmdBus 把小指令交给 MQTT Broker；正文仍走 HTTPS。
type CmdBus interface {
	// 把小指令推给该厂，正文不走这里。
	Publish(factoryID uuid.UUID, payload []byte) error
	// 等该厂回执，超时则这次问询失败。
	Call(ctx context.Context, factoryID uuid.UUID, reqID string, payload []byte) ([]byte, error)
	// 断开时丢掉未完成问询，避免串厂。
	Drop(factoryID uuid.UUID)
}

// SetBus 挂上厂端指令总线；测试可不挂。
func (s *Service) SetBus(b CmdBus) {
	// 挂上厂端指令总线，测试可以不挂。
	s.kernel.bus = b
}

// VerifyFactoryProof 验厂钥对时间窗签名；停用/注销仍可通过，才能推治理状态。
func (s *Channel) VerifyFactoryProof(ctx context.Context, factoryID uuid.UUID, unix int64, sig []byte) error {
	// 取当前时间，失败就不能继续。
	now := time.Now().Unix()
	// 时间超出允许窗口则拒绝，防止过期签名重放。
	if d := now - unix; d > mqttProofSkew || d < -mqttProofSkew {
		return domain.ErrUnauthorized
	}
	// 按工厂名录处理。
	_, err := s.store.FactoryByID(ctx, factoryID)
	// 没有这家厂或状态不对就拒绝。
	if err != nil {
		// 没有这条就按不存在处理，不当成别的故障。
		if errors.Is(err, domain.ErrNotFound) {
			return domain.ErrUnauthorized
		}
		return err
	}
	// 按工厂名录处理。
	key, err := s.store.FactoryPublicKey(ctx, factoryID)
	// 没有这家厂或状态不对就拒绝。
	if err != nil {
		// 没有这条就按不存在处理，不当成别的故障。
		if errors.Is(err, domain.ErrNotFound) {
			return domain.ErrUnauthorized
		}
		return err
	}
	// 厂钥验签失败则拒绝连接，不当已认领。
	if !nodekey.Verify(key.PublicKey, nodekey.MQTTConnectPayload(factoryID, unix), sig) {
		return domain.ErrUnauthorized
	}
	return nil
}

// HandleFactoryUp 处理无问询号的上行：收下厂端正在跑的版本；租约只走 HTTPS，不经 MQTT 发。
func (s *Channel) HandleFactoryUp(ctx context.Context, factoryID uuid.UUID, payload []byte) {
	// 先留空，解开载荷成功再按类型处理。
	var cmd Cmd
	// 载荷解开失败则拒绝，不按坏包继续。
	if json.Unmarshal(payload, &cmd) != nil {
		return
	}
	// 按指令类型分发，不认识的（含旧的续租请求）直接丢掉。
	switch cmd.Typ {
	// 这是厂端自报版本，不带安装包正文。
	case CmdPresence:
		// 会话仍在线才刷新最近见到；离线行不动。
		_ = s.TouchChannel(ctx, factoryID)
		// 做完这一步再继续。
		_ = s.ReportFactoryRelease(ctx, factoryID, cmd.WebVersion, cmd.WebVersionName, cmd.ServiceVersion, cmd.ServiceVersionName)
		// 顺带记下各台设备最近登录，失败只等下一轮保活。
		_ = s.ReportClientLogins(ctx, factoryID, cmd.ClientLogins)
	}
}

// CallFactory 经 MQTT 问该厂升档清单或快照；先拦已注销、停用，再判离线。
func (s *Service) CallFactory(ctx context.Context, factoryID uuid.UUID, cmd Cmd) (Cmd, error) {
	// 先读名录，注销与停用不论有没有总线都先拦。
	fac, err := s.store.FactoryByID(ctx, factoryID)
	// 没有这家厂或状态不对就拒绝。
	if err != nil {
		return Cmd{}, err
	}
	// 已注销的厂不能再启用或认领。
	if fac.Status == FactoryRetired {
		return Cmd{}, domain.ErrFactoryRetired
	}
	// 停用的厂拒绝新操作，只能再被启用。
	if fac.Status == FactoryDisabled {
		return Cmd{}, domain.ErrFactoryDisabled
	}
	// 没挂指令总线就问不到厂，测试可以不挂。
	if s.bus == nil {
		return Cmd{}, domain.ErrFactoryOffline
	}
	// 厂端不在线就不能做这件要通道的事。
	if !fac.ChannelOnline {
		return Cmd{}, domain.ErrFactoryOffline
	}
	// 空和有值走不同路，避免把空白写进名录。
	if cmd.ReqID == "" {
		// 编译用来认缝隙目录的匹配式。
		cmd.ReqID = uuid.NewString()
	}
	// 问询号填好再签，签名连问询号一起覆盖。
	signed, err := s.signCmd(factoryID, cmd)
	// 签不出就拒绝，不发无签名的问询。
	if err != nil {
		return Cmd{}, err
	}
	// 编成字节再送出。
	raw, err := json.Marshal(signed)
	// 编不出就拒绝，不发送半截。
	if err != nil {
		return Cmd{}, err
	}
	// 等这家厂回执，失败就不能继续。
	reply, err := s.bus.Call(ctx, factoryID, cmd.ReqID, raw)
	// 超时则这次问询失败。
	if err != nil {
		return Cmd{}, domain.ErrFactoryOffline
	}
	// 先留空指令，认准类型再填载荷。
	var out Cmd
	// 载荷解开失败则拒绝，不按坏包继续。
	if err := json.Unmarshal(reply, &out); err != nil {
		return Cmd{}, domain.ErrFactoryOffline
	}
	// 回执带了错误就按失败，不当成拉到了。
	if out.Error != "" {
		// 把厂端错误收成拒绝原因。
		return Cmd{}, mapFactoryUpErr(out.Error)
	}
	return out, nil
}

// DropFactorySession 踢掉该厂 MQTT 会话。
func (s *Service) DropFactorySession(factoryID uuid.UUID) {
	// 没挂指令总线就跳过推送，测试可以不挂。
	if s.bus != nil {
		// 丢掉这家厂未完成的问询。
		s.bus.Drop(factoryID)
	}
}

// 把厂端英文错误收回本侧业务错误。
func mapFactoryUpErr(msg string) error {
	// 按回执内容决定成功还是拒绝。
	switch msg {
	// 没有这条记录，按不存在拒绝。
	case domain.ErrNotFound.Error():
		return domain.ErrNotFound
	// 没有这份许可，按拒绝回给调用方。
	case domain.ErrForbidden.Error():
		return domain.ErrForbidden
	// 不是可用资产，不能当已发布使用。
	case domain.ErrAssetNotAvailable.Error():
		return domain.ErrAssetNotAvailable
	// 不可复制不得升档，在这里挡住。
	case domain.ErrAssetNotCopyable.Error():
		return domain.ErrAssetNotCopyable
	// 摘要对不上，按损坏拒绝。
	case domain.ErrIntegrity.Error():
		return domain.ErrIntegrity
	// 依赖缺失或错配，整次按这个拒绝。
	case domain.ErrAssetDependency.Error():
		return domain.ErrAssetDependency
	// 其余情况走这里，避免漏掉一种状态。
	default:
		return domain.ErrFactoryOffline
	}
}

// 向这一家厂发一条指令。
func (k *kernel) publishFactory(factoryID uuid.UUID, cmd Cmd) {
	// 没挂指令总线就跳过推送，测试可以不挂。
	if k.bus == nil {
		return
	}
	// 绑定这家厂签名，转投或伪造的厂端验不过。
	signed, err := k.signCmd(factoryID, cmd)
	// 签不出就不发，厂端不会收到无签名的新格式。
	if err != nil {
		return
	}
	// 编成字节再送出。
	raw, err := json.Marshal(signed)
	// 编不出就拒绝，不发送半截。
	if err != nil {
		return
	}
	// 发布给该收到的一方。
	_ = k.bus.Publish(factoryID, raw)
}

// 向所有有效厂发同一条指令。
func (k *kernel) publishActive(ctx context.Context, cmd Cmd) {
	// 列出这一批供后面筛选。
	facs, err := k.store.ListFactories(ctx)
	// 列出失败就拒绝，避免交出不完整结果。
	if err != nil {
		return
	}
	// 逐厂处理，某一厂失败不改其他厂。
	for _, fac := range facs {
		// 不是有效厂就只给状态，不再发业务指令。
		if fac.Status != FactoryActive {
			continue
		}
		// 把变更推给这家厂。
		k.publishFactory(fac.ID, cmd)
	}
}

// 可用或停用修订才通知厂端去拉。
func (k *kernel) notifyAsset(ctx context.Context, a Asset) {
	// 已停用则拒绝变更，正文和依赖都锁住。
	if a.Status != AssetAvailable && a.Status != AssetDisabled {
		return
	}
	// 只推给仍有效的厂。
	k.publishActive(ctx, Cmd{Typ: CmdClosure, AssetID: a.ID.String(), Revision: a.Revision, Kind: a.Kind})
}

// notifyUnblockedProjects 工艺发布后补通知引用它、且依赖都已发布的可用工程；厂里已有同一修订的会自己跳过。
// 只由工艺触发，工程的通知不再往外带，不会绕回来。
func (k *kernel) notifyUnblockedProjects(ctx context.Context, processID uuid.UUID) {
	// 找出这次能组齐包的工程。
	list, err := k.store.DeliverableReferrers(ctx, processID)
	// 查不出只记日志，工艺已经发布成功；厂端重连全量补拉时还会再收。
	if err != nil {
		// 带上工艺身份，方便对照是哪次发布。
		slog.Warn("list projects to renotify", "asset", processID, "err", err)
		return
	}
	// 逐个通知，每个工程只发一次。
	for _, a := range list {
		// 和工程自己发布时发的是同一种通知。
		k.notifyAsset(ctx, a)
	}
}

// notifyPlatformFS 把当前平台目录推给有效厂，路径变更不必再升修订。
func (k *kernel) notifyPlatformFS(ctx context.Context, kind string) {
	// 按是不是工程决定要不要核对焊道和依赖。
	if kind != KindProcess && kind != KindProject {
		return
	}
	// 读平台级的这一份。
	layout, err := k.store.PlatformFSLayout(ctx, kind)
	// 厂级数据不在这里查。
	if err != nil {
		return
	}
	// 编成字节再送出。
	raw, err := json.Marshal(layout)
	// 编不出就拒绝，不发送半截。
	if err != nil {
		return
	}
	// 只推给仍有效的厂。
	k.publishActive(ctx, Cmd{Typ: CmdFSApply, Kind: kind, Snapshot: raw})
}

// 删除后通知厂端撤回展示。
func (k *kernel) notifyRetract(ctx context.Context, assetID uuid.UUID) {
	// 只推给仍有效的厂。
	k.publishActive(ctx, Cmd{Typ: CmdRetract, AssetID: assetID.String()})
}

// 模版修订升高只通知这一份。
func (k *kernel) notifyTemplate(ctx context.Context, id uuid.UUID, kind string, revision int64) {
	// 只推给仍有效的厂。
	k.publishActive(ctx, Cmd{Typ: CmdTemplate, TemplateID: id.String(), Kind: kind, Revision: revision})
}

// notifyRemainingTemplates 删掉一份模版后把剩下的各份和两类全集再推一遍，厂端据此撤下已删的。
func (k *kernel) notifyRemainingTemplates(ctx context.Context) {
	// 读当前工艺各份，读不到就不推这一类。
	procs, err := k.ensureProcessTemplates(ctx)
	// 读到了才推，失败留给厂端重连补拉。
	if err == nil {
		// 逐份通知厂端来拉当前修订。
		for _, t := range procs {
			// 推这一份的身份和修订。
			k.notifyTemplate(ctx, t.ID, t.Kind, t.Revision)
		}
		// 再推工艺全集，厂端撤下不在里面的。
		k.publishActive(ctx, templateSetCmd(KindProcess, procs))
	}
	// 读当前工程各份，读不到就到此为止。
	projects, err := k.ensureProjectItems(ctx)
	// 读不到就不推工程这一类。
	if err != nil {
		return
	}
	// 逐份通知厂端来拉当前修订。
	for _, t := range projects {
		// 推这一份的身份和修订。
		k.notifyTemplate(ctx, t.ID, t.Kind, t.Revision)
	}
	// 再推工程全集，厂端撤下不在里面的。
	k.publishActive(ctx, templateSetCmd(KindProject, projects))
}

// notifyProjectTemplateSet 把当前工程模版全集推给各厂。
func (k *kernel) notifyProjectTemplateSet(ctx context.Context) {
	// 读当前工程各份。
	projects, err := k.ensureProjectItems(ctx)
	// 读不到就不推，留给厂端重连补拉。
	if err != nil {
		return
	}
	// 推全集。
	k.publishActive(ctx, templateSetCmd(KindProject, projects))
}

// notifyProcessTemplateSet 把当前工艺模版全集推给各厂。
func (k *kernel) notifyProcessTemplateSet(ctx context.Context) {
	// 读当前工艺各份。
	procs, err := k.ensureProcessTemplates(ctx)
	// 读不到就不推，留给厂端重连补拉。
	if err != nil {
		return
	}
	// 推全集。
	k.publishActive(ctx, templateSetCmd(KindProcess, procs))
}

// templateSetCmd 把某类当前全部模版收成一条全集指令；没有模版时 templateIds 为空、full 仍为真。
func templateSetCmd(kind string, rows []ContentTemplate) Cmd {
	// 按数量先准备容器。
	ids := make([]string, 0, len(rows))
	// 只收这一类的身份，别的类不混进来。
	for _, t := range rows {
		// 种类不符的跳过，全集只说这一类。
		if t.Kind != kind {
			continue
		}
		// 把这一项接进结果。
		ids = append(ids, t.ID.String())
	}
	return Cmd{Typ: CmdTemplateSet, Kind: kind, Full: true, TemplateIDs: ids}
}

// 厂服务包或客户端包发布后通知已认领有效厂去拉，不含字节。
func (k *kernel) notifyFactoryPack(ctx context.Context, row SoftwareRelease) {
	// 字数不在允许范围就拒绝，避免空名或超长。
	if row.Version < 1 || (row.Kind != SoftwareClientAPK && row.Kind != SoftwareFactoryService) {
		return
	}
	// 列出这一批供后面筛选。
	facs, err := k.store.ListFactories(ctx)
	// 列出失败就拒绝，避免交出不完整结果。
	if err != nil {
		return
	}
	// 组一条软件包指令，正文仍走拉取。
	cmd := Cmd{Typ: CmdSoftware, Kind: row.Kind, Version: row.Version, VersionName: row.VersionName}
	// 逐厂处理，某一厂失败不改其他厂。
	for _, fac := range facs {
		// 未认领或已停用/注销的厂没有通道，不必通知。
		if fac.Status != FactoryActive || fac.EnrolledAt == nil {
			continue
		}
		// 把变更推给这家厂。
		k.publishFactory(fac.ID, cmd)
	}
}

// 治理状态变更立刻推给该厂。
func (k *kernel) notifyLifecycle(fac Factory) {
	// 把变更推给这家厂。
	k.publishFactory(fac.ID, Cmd{
		Typ: CmdFactoryState, Status: fac.Status, Revision: fac.LifecycleRevision, ShortCode: fac.ShortCode, FactoryName: fac.Name,
	})
}

// 注销或除名时踢掉 MQTT 会话。
func (k *kernel) dropFactory(factoryID uuid.UUID) {
	// 没挂指令总线就跳过推送，测试可以不挂。
	if k.bus != nil {
		// 丢掉这家厂未完成的问询。
		k.bus.Drop(factoryID)
	}
}

// 改分时先通知旧厂作废，再通知新厂绑定。
func (k *kernel) notifyClient(row Client, oldFactory *uuid.UUID) {
	// 还没有准备好就停，避免空着往下用。
	if oldFactory != nil && (row.FactoryID == nil || *oldFactory != *row.FactoryID) {
		// 把变更推给这家厂。
		k.publishFactory(*oldFactory, Cmd{
			Typ: CmdClientVoid, ClientID: row.ID.String(), BindingRevision: row.BindingRevision,
		})
	}
	// 还没有准备好就停，避免空着往下用。
	if row.FactoryID != nil {
		// 把变更推给这家厂。
		k.publishFactory(*row.FactoryID, Cmd{
			Typ: CmdClientBind, ClientID: row.ID.String(), ClientName: row.Name,
			ClientShortCode: row.ShortCode, DeviceSerial: row.DeviceSerial,
			PublicKey: row.PublicKey, BindingRevision: row.BindingRevision,
		})
	}
}
