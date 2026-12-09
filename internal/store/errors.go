package store

import (
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// 资源仓库的通用错误，API 模块据此映射 HTTP 状态码。
var (
	// ErrNotFound：按 ID 读、改、删时不存在（或已被并发删除）。
	ErrNotFound = errors.New("resource not found")
	// ErrConflict：违反应用级唯一约束（例如节点重名），附带中文说明。
	ErrConflict = errors.New("resource conflict")
	// ErrUnavailable：数据库连接尚不存在（面板未完成初始化），API 层映射成 503。
	ErrUnavailable = errors.New("database not ready")
)

// ConflictError 说明是哪条唯一约束冲突，Error() 直接面向用户。
type ConflictError struct{ Message string }

func (e *ConflictError) Error() string { return e.Message }
func (e *ConflictError) Unwrap() error { return ErrConflict }

// conflictf 生成中文冲突说明；format 由模块内常量传入，不是用户输入。
func conflictf(format string, args ...any) error {
	return &ConflictError{Message: fmt.Sprintf(format, args...)}
}

// isUniqueViolation 识别两种驱动的唯一约束冲突：
// SQLite 是 extended code SQLITE_CONSTRAINT_UNIQUE / PRIMARYKEY，PostgreSQL 是 SQLSTATE 23505。
func isUniqueViolation(err error) bool {
	if se, ok := errors.AsType[*sqlite.Error](err); ok {
		code := se.Code()
		return code == sqlite3.SQLITE_CONSTRAINT_UNIQUE || code == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY
	}
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok {
		return pe.Code == "23505"
	}
	return false
}
