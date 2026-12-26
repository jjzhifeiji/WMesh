package store

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"gorm.io/gorm"

	"wmesh/factory/internal/platform/domain"
)

const (
	CacheScopeAll     = "all"     // 该人获准的全部工程（仍受上限）
	CacheScopeCurrent = "current" // 只缓存当前激活工程及其成员工艺
)

// AppSessionForever 登录时效为 0（直到退出）时示教器会话写的到期时刻，远日表示不按时钟作废。
var AppSessionForever = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// ClientPolicy 是本厂一行 Client 策略，对本厂全部 Client 生效。
type ClientPolicy struct {
	Revision          int64           `json:"revision"`          // 策略修订；Client 只接受更高
	MaxCachedProjects int             `json:"maxCachedProjects"` // 每 Client 工程份上限，≥1
	CacheScope        string          `json:"cacheScope"`        // current / all
	PersistUnwrapKey  bool            `json:"persistUnwrapKey"`  // 解封钥可否落盘；退出或登录到期必清
	KeyTTLSeconds     int64           `json:"keyTtlSeconds"`     // 登录时效秒；0 表示直到退出，进程内不踢
	EncryptPouch      bool            `json:"encryptPouch"`      // 本机袋是否 SQLCipher；关则明文 SQLite
	Extra             json.RawMessage `json:"extra"`             // 本厂扩展键；Client 忽略未知
}

// 本厂客户端策略的落库行，全表一行。
type factorySettingsRow struct {
	ID                int16           `gorm:"primaryKey"`                          // 固定 1
	MaxCachedProjects int             `gorm:"column:max_cached_projects;not null"` // 缓存上限
	Revision          int64           `gorm:"column:revision;not null"`            // 策略修订
	CacheScope        string          `gorm:"column:cache_scope;not null"`         // current / all
	PersistUnwrapKey  bool            `gorm:"column:persist_unwrap_key;not null"`  // 解封钥可否落盘
	KeyTTLSeconds     int64           `gorm:"column:key_ttl_seconds;not null"`     // 登录时效秒
	EncryptPouch      bool            `gorm:"column:encrypt_pouch;not null"`       // 本机袋是否加密
	Extra             json.RawMessage `gorm:"column:extra;type:jsonb;not null"`    // 扩展键
}

// 指定落库表名，避免查询时按类型名去猜。
func (factorySettingsRow) TableName() string { return "factory_settings" }

// ClientPolicy 读本厂这一行策略。
func (s *Store) ClientPolicy(ctx context.Context) (ClientPolicy, error) {
	// 准备承接查到的本厂策略。
	var row factorySettingsRow
	// 按条件取一行失败就停，避免带着错误继续。
	if err := s.db.WithContext(ctx).First(&row, "id = 1").Error; err != nil {
		return ClientPolicy{}, err
	}
	// 库行收成对外结果再交回。
	return policyFromRow(row)
}

// SetClientPolicy 写入本厂策略并升高修订；上限须 ≥1，范围只认 current/all。
// 同一事务把在线示教器会话按新时效延长：示教器收到策略会按登录时刻重算到期，厂端不跟上就会提前踢人。
func (s *Store) SetClientPolicy(ctx context.Context, in ClientPolicy) (ClientPolicy, error) {
	// 上限、范围或时效不合法就拒绝写入。
	if err := assertClientPolicy(in); err != nil {
		return ClientPolicy{}, err
	}
	// 先整理扩展键，结果留给紧跟着的判断。
	extra, err := normalizeExtra(in.Extra)
	// 整理扩展键失败就停，避免带着错误继续。
	if err != nil {
		return ClientPolicy{}, err
	}
	// 策略和会话到期一起改，中途失败就整单回滚。
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 每次超管写入都加修订，Client 之后只收更高修订。
		res := tx.Model(&factorySettingsRow{}).Where("id = 1").Updates(map[string]any{
			"max_cached_projects": in.MaxCachedProjects,
			"cache_scope":         in.CacheScope,
			"persist_unwrap_key":  in.PersistUnwrapKey,
			"key_ttl_seconds":     in.KeyTTLSeconds,
			"encrypt_pouch":       in.EncryptPouch,
			"extra":               []byte(extra),
			"revision":            gorm.Expr("revision + 1"),
		})
		// 更新失败则交回库错误，不能当成已经改完。
		if res.Error != nil {
			return res.Error
		}
		// 没有改到行就当目标不存在。
		if res.RowsAffected == 0 {
			return domain.ErrNotFound
		}
		// 已登录的示教器跟着放宽。
		return extendAppSessionsTx(tx, in.KeyTTLSeconds)
	})
	// 没改成就停，避免带着错误继续。
	if err != nil {
		return ClientPolicy{}, err
	}
	// 做完读本厂策略后把结果交回。
	return s.ClientPolicy(ctx)
}

// extendAppSessionsTx 把未过期的示教器会话按登录时刻加新时效延长；只延长不缩短，网页会话不动。
func extendAppSessionsTx(tx *gorm.DB, ttlSeconds int64) error {
	// 零表示直到退出，直接推到远日。
	until := gorm.Expr("GREATEST(expires_at, ?)", AppSessionForever)
	// 有时效就从登录时刻算起，和新登录同一口径。
	if ttlSeconds > 0 {
		// 比原来早就留着原来的，缩短时效不提前作废。
		until = gorm.Expr("GREATEST(expires_at, created_at + ? * INTERVAL '1 second')", ttlSeconds)
	}
	// 已过期的不救活，只动还有效的示教器会话。
	return tx.Model(&Session{}).Where("kind = ? AND expires_at > ?", SessionKindApp, time.Now().UTC()).Update("expires_at", until).Error
}

// CacheLimit 读本厂 Client 工程缓存上限。
func (s *Store) CacheLimit(ctx context.Context) (int, error) {
	// 先拿到这一步的结果，后面断言还要用。
	p, err := s.ClientPolicy(ctx)
	// 读本厂策略失败就停，避免带着错误继续。
	if err != nil {
		return 0, err
	}
	return p.MaxCachedProjects, nil
}

// SetCacheLimit 只改上限并升高策略修订，须 ≥1。
func (s *Store) SetCacheLimit(ctx context.Context, n int) error {
	// 先读本厂策略，结果留给紧跟着的判断。
	cur, err := s.ClientPolicy(ctx)
	// 读本厂策略失败就停，避免带着错误继续。
	if err != nil {
		return err
	}
	// 只换缓存上限，其余策略保持原样。
	cur.MaxCachedProjects = n
	// 先写入本厂策略，结果留给紧跟着的判断。
	_, err = s.SetClientPolicy(ctx, cur)
	return err
}

// 库行收成策略视图，扩展键缺省当空对象。
func policyFromRow(row factorySettingsRow) (ClientPolicy, error) {
	// 先整理扩展键，结果留给紧跟着的判断。
	extra, err := normalizeExtra(row.Extra)
	// 整理扩展键失败就停，避免带着错误继续。
	if err != nil {
		return ClientPolicy{}, err
	}
	return ClientPolicy{
		Revision:          row.Revision,
		MaxCachedProjects: row.MaxCachedProjects,
		CacheScope:        row.CacheScope,
		PersistUnwrapKey:  row.PersistUnwrapKey,
		KeyTTLSeconds:     row.KeyTTLSeconds,
		EncryptPouch:      row.EncryptPouch,
		Extra:             extra,
	}, nil
}

// 上限、范围和时效不合法则拒绝写入。
func assertClientPolicy(in ClientPolicy) error {
	// 缓存上限至少为一，否则拒绝写入。
	if in.MaxCachedProjects < 1 {
		return domain.ErrForbidden
	}
	// 范围只认全部或当前，别的拒绝。
	if in.CacheScope != CacheScopeAll && in.CacheScope != CacheScopeCurrent {
		return domain.ErrForbidden
	}
	// 登录时效不能为负，否则拒绝。
	if in.KeyTTLSeconds < 0 {
		return domain.ErrForbidden
	}
	return nil
}

// 扩展键必须是 JSON 对象；空或 null 当 {}。
func normalizeExtra(raw json.RawMessage) (json.RawMessage, error) {
	// 去掉首尾空白，纯空白不当有效内容。
	trim := bytes.TrimSpace(raw)
	// 空或空值就当成空对象，避免坏扩展键。
	if len(trim) == 0 || string(trim) == "null" {
		// 把这一步的结果交回给调用方。
		return json.RawMessage(`{}`), nil
	}
	// 准备承接查到的那一行。
	var obj map[string]any
	// 还原正文失败就停，避免带着错误继续。
	if err := json.Unmarshal(trim, &obj); err != nil {
		return nil, domain.ErrForbidden
	}
	// 收成正文再往下用，避免半截结构落库。
	out, err := json.Marshal(obj)
	// 收成正文失败就停，避免带着错误继续。
	if err != nil {
		return nil, err
	}
	// 把这一步的结果交回给调用方。
	return json.RawMessage(out), nil
}
