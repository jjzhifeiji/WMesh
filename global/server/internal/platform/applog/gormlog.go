package applog

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// gormSlowQuery 是一条语句跑多久算慢。
const gormSlowQuery = 500 * time.Millisecond

// gormLog 把数据库层日志收进同一份 JSON：查不到记录不算事，语句失败记错误级，慢语句记告警级。
type gormLog struct{}

// GormLogger 交出给 gorm 用的日志器，替掉它自带的带颜色文本输出。
func GormLogger() logger.Interface { return gormLog{} }

// LogMode 级别由本包自己定，不随 gorm 的开关变。
func (g gormLog) LogMode(logger.LogLevel) logger.Interface { return g }

// Info 数据库层的提示不进日志。
func (gormLog) Info(context.Context, string, ...any) {}

// Warn 数据库层的告警按告警级记。
func (gormLog) Warn(_ context.Context, msg string, args ...any) {
	// 按原格式拼好再记。
	slog.Warn("db warn", "detail", fmt.Sprintf(msg, args...))
}

// Error 数据库层的错误按错误级记。
func (gormLog) Error(_ context.Context, msg string, args ...any) {
	// 按原格式拼好再记。
	slog.Error("db error", "detail", fmt.Sprintf(msg, args...))
}

// Trace 每条语句跑完都会到这里：查不到记录是业务常态不记，别的失败和慢语句才记。
func (gormLog) Trace(_ context.Context, begin time.Time, fc func() (string, int64), err error) {
	// 算这条语句用了多久。
	elapsed := time.Since(begin)
	// 是不是真失败：查不到记录不算。
	failed := err != nil && !errors.Is(err, gorm.ErrRecordNotFound)
	// 没失败也不慢就不记。
	if !failed && elapsed < gormSlowQuery {
		return
	}
	// 取出语句和行数，参数已被 ParamsFilter 去掉。
	sql, rows := fc()
	// 失败按错误级记。
	if failed {
		// 记下失败的语句和原因。
		slog.Error("db query failed", "err", err, "sql", sql, "rows", rows, "ms", elapsed.Milliseconds())
		return
	}
	// 只是慢就按告警级记。
	slog.Warn("db slow query", "sql", sql, "rows", rows, "ms", elapsed.Milliseconds())
}

// ParamsFilter 语句只留占位符，令牌哈希这类参数值不进日志。
func (gormLog) ParamsFilter(_ context.Context, sql string, _ ...any) (string, []any) {
	return sql, nil
}
