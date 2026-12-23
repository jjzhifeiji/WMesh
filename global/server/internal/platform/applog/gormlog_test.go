package applog

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

// 查不到记录不记，真失败记错误级，慢语句记告警级。
func TestGormLoggerLevels(t *testing.T) {
	// 接住输出。
	var buf bytes.Buffer
	// 用内存输出建默认日志。
	New(&buf, "test", "test")
	// 取出给 gorm 用的日志器。
	g := GormLogger()
	// 准备一条固定语句。
	fc := func() (string, int64) { return "SELECT 1", 0 }
	// 查不到记录。
	g.Trace(context.Background(), time.Now(), fc, gorm.ErrRecordNotFound)
	// 不该有任何输出。
	if buf.Len() != 0 {
		// 对不上就报出实际输出。
		t.Fatalf("record not found should be silent, got %s", buf.String())
	}
	// 真失败。
	g.Trace(context.Background(), time.Now(), fc, errors.New("boom"))
	// 该是错误级。
	if !strings.Contains(buf.String(), `"level":"ERROR"`) {
		// 对不上就报出实际输出。
		t.Fatalf("want ERROR, got %s", buf.String())
	}
	// 清空再看慢语句。
	buf.Reset()
	// 一秒前开始的语句算慢。
	g.Trace(context.Background(), time.Now().Add(-time.Second), fc, nil)
	// 该是告警级。
	if !strings.Contains(buf.String(), `"level":"WARN"`) {
		// 对不上就报出实际输出。
		t.Fatalf("want WARN, got %s", buf.String())
	}
}
