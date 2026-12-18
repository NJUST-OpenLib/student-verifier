package store

import (
	"database/sql"
	"errors"
	"strings"

	"modernc.org/sqlite"
)

// SQLite 约束错误码。
const (
	sqliteConstraintPrimaryKey = 1555
	sqliteConstraintUnique     = 2067
)

// 领域错误。
var (
	ErrTicketReused      = errors.New("票据已被使用")
	ErrProfileNotFound   = errors.New("学生档案不存在")
	ErrCodeNotFound      = errors.New("验证码不存在或已失效")
	ErrCodeConsumed      = errors.New("验证码已使用")
	ErrCasdoorUserBound  = errors.New("该账号中心账号已绑定其他学号")
	ErrStudentIDBound    = errors.New("该学号已绑定其他账号中心账号")
	ErrAccountHasPrimary = errors.New("该账号中心账号已绑定其他学号")
	ErrIdentityBound     = errors.New("该登录方式已绑定其他账号")
	ErrUserNotFound      = errors.New("账号记录不存在")
	ErrDeviceNotFound    = errors.New("设备记录不存在")
)

// Store 封装全部数据访问逻辑。
type Store struct {
	db *sql.DB
}

// New 创建数据访问对象。
func New(handle *sql.DB) *Store {
	return &Store{db: handle}
}

// DB 暴露底层连接，供需要事务的调用方使用。
func (s *Store) DB() *sql.DB {
	return s.db
}

func isUniqueViolation(err error) bool {
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		code := sqliteErr.Code()
		return code == sqliteConstraintUnique || code == sqliteConstraintPrimaryKey
	}
	return strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func isNoRows(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}
