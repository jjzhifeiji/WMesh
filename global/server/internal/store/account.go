package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"wmesh/global/internal/platform/domain"
	"wmesh/global/internal/platform/id"
)

// Admin 是 WAN 唯一管理员；表上有单行约束，不能再邀请第二人。
type Admin struct {
	ID           uuid.UUID `gorm:"type:uuid;primaryKey" json:"id"`        // WAN 管理员稳定身份
	LoginName    string    `gorm:"not null;uniqueIndex" json:"loginName"` // WAN 登录名，全库唯一
	PasswordHash string    `gorm:"not null" json:"-"`                     // 日常密码哈希，只存在 WAN 库
	CreatedAt    time.Time `gorm:"not null" json:"createdAt"`             // 账号创建时间
}

// 管理员账号落这张表，不跟结构体复数走。
func (Admin) TableName() string { return "wan_admins" }

// Session 是 WAN 管理员会话；库里只存令牌哈希。
type Session struct {
	ID        uuid.UUID `gorm:"type:uuid;primaryKey" json:"id"`    // 会话稳定身份
	AdminID   uuid.UUID `gorm:"type:uuid;not null" json:"adminId"` // 持有该会话的 WAN 管理员
	TokenHash string    `gorm:"not null;uniqueIndex" json:"-"`     // 会话令牌哈希，不存原文
	CreatedAt time.Time `gorm:"not null" json:"createdAt"`         // 会话建立时间
	ExpiresAt time.Time `gorm:"not null" json:"expiresAt"`         // 过期后此会话立刻无效
}

// 会话落这张表，只存令牌哈希不存原文。
func (Session) TableName() string { return "sessions" }

// CreateAdmin 写入 WAN 管理员；单行唯一索引保证不能有第二个。
func (s *Store) CreateAdmin(ctx context.Context, loginName, passwordHash string) (Admin, error) {
	// 组好管理员这一行，密码只存哈希。
	row := Admin{
		ID:           id.New(),
		LoginName:    loginName,
		PasswordHash: passwordHash,
		CreatedAt:    time.Now().UTC(),
	}
	// 写入失败先停住，再看是重复还是约束没过。
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		// 已经有管理员，不能再写入第二人。
		if domain.IsUniqueViolation(err) {
			return Admin{}, domain.ErrWANAdminExists
		}
		return Admin{}, err
	}
	return row, nil
}

// sessionKeepExpired 是过期会话还留多久再清：留一段方便分清「过期」和「没有这个会话」。
const sessionKeepExpired = 7 * 24 * time.Hour

// CreateSession 写入 WAN 会话；库里只存令牌哈希。
func (s *Store) CreateSession(ctx context.Context, adminID uuid.UUID, tokenHash string, expiresAt time.Time) (Session, error) {
	// 顺手清掉过期已满七天的会话，表不会一直涨；清不掉不挡登录。
	_ = s.db.WithContext(ctx).Where("expires_at < ?", time.Now().UTC().Add(-sessionKeepExpired)).Delete(&Session{}).Error
	// 组好会话这一行，库里只放令牌哈希。
	row := Session{
		ID:        id.New(),
		AdminID:   adminID,
		TokenHash: tokenHash,
		CreatedAt: time.Now().UTC(),
		ExpiresAt: expiresAt,
	}
	// 写入失败先停住，再看是重复还是约束没过。
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		// 同一令牌不能再开一会话。
		if domain.IsUniqueViolation(err) {
			return Session{}, domain.ErrDuplicateSession
		}
		return Session{}, err
	}
	return row, nil
}

// AdminCount 数 WAN 管理员行，用来判断是否已引导。
func (s *Store) AdminCount(ctx context.Context) (int64, error) {
	// 准备接住行数，不能事先把零当成没有。
	var n int64
	// 数一下有几名管理员，用来判断引导过没有。
	err := s.db.WithContext(ctx).Model(&Admin{}).Count(&n).Error
	return n, err
}

// AdminByLogin 按登录名取唯一管理员。
func (s *Store) AdminByLogin(ctx context.Context, loginName string) (Admin, error) {
	// 准备接住库里的那一行，没有再另作处理。
	var row Admin
	// 取不到或库出错先停住，再区分没有还是故障。
	if err := s.db.WithContext(ctx).First(&row, "login_name = ?", loginName).Error; err != nil {
		// 没有这一行就按不存在交回，不当成库故障。
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Admin{}, domain.ErrNotFound
		}
		return Admin{}, err
	}
	return row, nil
}

// AdminByID 按稳定身份取管理员。
func (s *Store) AdminByID(ctx context.Context, id uuid.UUID) (Admin, error) {
	// 准备接住库里的那一行，没有再另作处理。
	var row Admin
	// 取不到或库出错先停住，再区分没有还是故障。
	if err := s.db.WithContext(ctx).First(&row, "id = ?", id).Error; err != nil {
		// 没有这一行就按不存在交回，不当成库故障。
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Admin{}, domain.ErrNotFound
		}
		return Admin{}, err
	}
	return row, nil
}

// SessionByTokenHash 按令牌哈希取会话；过期立刻无效。
func (s *Store) SessionByTokenHash(ctx context.Context, tokenHash string) (Session, error) {
	// 准备接住库里的那一行，没有再另作处理。
	var row Session
	// 取不到或库出错先停住，再区分没有还是故障。
	if err := s.db.WithContext(ctx).First(&row, "token_hash = ?", tokenHash).Error; err != nil {
		// 没有这一行就按不存在交回，不当成库故障。
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Session{}, domain.ErrNotFound
		}
		return Session{}, err
	}
	// 过期会话立刻无效，不当权限缓存。
	if !row.ExpiresAt.After(time.Now().UTC()) {
		return Session{}, domain.ErrSessionExpired
	}
	return row, nil
}

// DeleteSessionByTokenHash 作废这一条会话；找不到算不存在。
func (s *Store) DeleteSessionByTokenHash(ctx context.Context, tokenHash string) error {
	// 按令牌哈希作废这一条会话。
	res := s.db.WithContext(ctx).Where("token_hash = ?", tokenHash).Delete(&Session{})
	// 写库报错就停，不能当成已经改成。
	if res.Error != nil {
		return res.Error
	}
	// 一行都没碰到，按不存在拒绝。
	if res.RowsAffected == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// SetAdminPassword 只改哈希，不改登录名，也不写第二人。
func (s *Store) SetAdminPassword(ctx context.Context, adminID uuid.UUID, passwordHash string) error {
	// 只改密码哈希，登录名保持不动。
	res := s.db.WithContext(ctx).Model(&Admin{}).Where("id = ?", adminID).Update("password_hash", passwordHash)
	// 写库报错就停，不能当成已经改成。
	if res.Error != nil {
		return res.Error
	}
	// 一行都没碰到，按不存在拒绝。
	if res.RowsAffected == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// ReplaceAdminPasswordKeepSession 同一事务换口令哈希，并作废除当前令牌外的会话。
func (s *Store) ReplaceAdminPasswordKeepSession(ctx context.Context, adminID uuid.UUID, passwordHash, keepTokenHash string) error {
	// 放进同一事务，换了口令却没清别的会话就整单回滚。
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 只改密码哈希，登录名保持不动。
		res := tx.Model(&Admin{}).Where("id = ?", adminID).Update("password_hash", passwordHash)
		// 写库报错就停，事务随之回滚。
		if res.Error != nil {
			return res.Error
		}
		// 一行都没碰到，按不存在拒绝。
		if res.RowsAffected == 0 {
			return domain.ErrNotFound
		}
		// 删掉除当前令牌外的会话，泄露出去的旧令牌立刻失效。
		return tx.Where("admin_id = ? AND token_hash <> ?", adminID, keepTokenHash).Delete(&Session{}).Error
	})
}

// DeleteSessionsForAdmin 作废该管理员全部在线会话；没有会话不算错。
func (s *Store) DeleteSessionsForAdmin(ctx context.Context, adminID uuid.UUID) error {
	// 作废该管理员的全部会话，没有会话也不算错。
	return s.db.WithContext(ctx).Where("admin_id = ?", adminID).Delete(&Session{}).Error
}

// adminResetRow 是按环境变量重置口令的一次性标记，每个登录名一行。
type adminResetRow struct {
	LoginName    string    `gorm:"primaryKey"` // 按配置重置过的登录名
	PasswordHash string    `gorm:"not null"`   // 重置所用口令的慢哈希，只用来认出同一口令
	ResetAt      time.Time `gorm:"not null"`   // 最近一次按配置重置的时刻
}

// 重置标记落这张表，不跟结构体复数走。
func (adminResetRow) TableName() string { return "wan_admin_resets" }

// AdminResetHash 取该登录名上次按配置重置所用口令的哈希；没重置过回不存在。
func (s *Store) AdminResetHash(ctx context.Context, loginName string) (string, error) {
	// 准备接住库里的那一行，没有再另作处理。
	var row adminResetRow
	// 取不到或库出错先停住，再区分没有还是故障。
	if err := s.db.WithContext(ctx).First(&row, "login_name = ?", loginName).Error; err != nil {
		// 没有这一行就按不存在交回，不当成库故障。
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", domain.ErrNotFound
		}
		return "", err
	}
	return row.PasswordHash, nil
}

// markAdminReset 记下这次按配置重置所用口令的哈希，已有就覆盖成这一次。
func markAdminReset(tx *gorm.DB, loginName, passwordHash string) error {
	// 同一登录名只留一行，再重置就改成新哈希和新时刻。
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "login_name"}},
		DoUpdates: clause.AssignmentColumns([]string{"password_hash", "reset_at"}),
	}).Create(&adminResetRow{LoginName: loginName, PasswordHash: passwordHash, ResetAt: time.Now().UTC()}).Error
}

// MarkAdminReset 只记重置标记，不动口令；引导时已按配置口令建号就用它。
func (s *Store) MarkAdminReset(ctx context.Context, loginName, passwordHash string) error {
	// 单独记一行标记，失败交回调用方。
	return markAdminReset(s.db.WithContext(ctx), loginName, passwordHash)
}

// ResetAdminPasswordMarked 同一事务覆盖口令哈希、作废全部会话并记下重置标记。
func (s *Store) ResetAdminPasswordMarked(ctx context.Context, adminID uuid.UUID, loginName, passwordHash string) error {
	// 放进同一事务，改了口令却没记标记就整单回滚，下次启动照样重来。
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 只改密码哈希，登录名保持不动。
		res := tx.Model(&Admin{}).Where("id = ?", adminID).Update("password_hash", passwordHash)
		// 写库报错就停，事务随之回滚。
		if res.Error != nil {
			return res.Error
		}
		// 一行都没碰到，按不存在拒绝。
		if res.RowsAffected == 0 {
			return domain.ErrNotFound
		}
		// 作废该管理员的全部会话，旧令牌立刻失效。
		if err := tx.Where("admin_id = ?", adminID).Delete(&Session{}).Error; err != nil {
			return err
		}
		// 标记存同一份慢哈希，下次启动拿配置口令核对即可认出。
		return markAdminReset(tx, loginName, passwordHash)
	})
}
