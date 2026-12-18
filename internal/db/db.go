package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// Open 打开 SQLite 数据库，启用 WAL、外键与忙等待，并完成连通性检查。
// SQLite 写入为串行操作，连接池固定为单连接以避免 SQLITE_BUSY 抖动。
func Open(ctx context.Context, path string) (*sql.DB, error) {
	if path == "" {
		return nil, fmt.Errorf("数据库路径为空")
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("创建数据库目录 %s 失败: %w", dir, err)
		}
	}

	dsn := fmt.Sprintf(
		"file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)",
		filepath.ToSlash(path),
	)
	handle, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败: %w", err)
	}
	handle.SetMaxOpenConns(1)
	handle.SetMaxIdleConns(1)
	handle.SetConnMaxLifetime(0)

	if err := handle.PingContext(ctx); err != nil {
		handle.Close()
		return nil, fmt.Errorf("数据库连通性检查失败: %w", err)
	}
	return handle, nil
}

// migrations 按顺序保存建表语句，通过 schema_migrations 表记录版本。
var migrations = []struct {
	version int
	name    string
	stmts   []string
}{
	{
		version: 1,
		name:    "初始表结构",
		stmts: []string{
			`CREATE TABLE IF NOT EXISTS system_settings (
				key        TEXT PRIMARY KEY,
				value      TEXT NOT NULL,
				updated_at TEXT NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS student_profiles (
				student_id     TEXT PRIMARY KEY,
				cas_account    TEXT NOT NULL DEFAULT '',
				email          TEXT NOT NULL DEFAULT '',
				casdoor_user   TEXT NOT NULL DEFAULT '',
				email_verified INTEGER NOT NULL DEFAULT 0,
				first_login_at TEXT NOT NULL,
				last_login_at  TEXT NOT NULL,
				login_count    INTEGER NOT NULL DEFAULT 0
			)`,
			`CREATE TABLE IF NOT EXISTS campus_tickets (
				ticket_hash TEXT PRIMARY KEY,
				student_id  TEXT NOT NULL,
				service     TEXT NOT NULL,
				client_ip   TEXT NOT NULL,
				consumed_at TEXT NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_campus_tickets_consumed_at ON campus_tickets(consumed_at)`,
			`CREATE TABLE IF NOT EXISTS email_verifications (
				id          INTEGER PRIMARY KEY AUTOINCREMENT,
				student_id  TEXT NOT NULL,
				email       TEXT NOT NULL,
				purpose     TEXT NOT NULL,
				code_hash   TEXT NOT NULL,
				attempts    INTEGER NOT NULL DEFAULT 0,
				expires_at  TEXT NOT NULL,
				consumed_at TEXT,
				created_at  TEXT NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_email_verifications_student ON email_verifications(student_id, purpose, created_at DESC)`,
			`CREATE TABLE IF NOT EXISTS audit_logs (
				id         INTEGER PRIMARY KEY AUTOINCREMENT,
				event      TEXT NOT NULL,
				student_id TEXT NOT NULL DEFAULT '',
				client_ip  TEXT NOT NULL DEFAULT '',
				detail     TEXT NOT NULL DEFAULT '',
				created_at TEXT NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_audit_logs_created_at ON audit_logs(created_at)`,
		},
	},
	{
		version: 2,
		name:    "账号中心账号唯一约束",
		// student_id 已由主键保证唯一；本迁移补上 casdoor_user 方向的唯一性，
		// 使同一个账号中心账号无法绑定多个学号（微信与 QQ 反复刷绑）。
		// 部分索引跳过空串，未绑定账号的档案不参与唯一性判定。
		stmts: []string{
			`UPDATE student_profiles SET casdoor_user = ''
			 WHERE casdoor_user <> ''
			   AND rowid NOT IN (
			     SELECT MIN(rowid) FROM student_profiles WHERE casdoor_user <> '' GROUP BY casdoor_user
			   )`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_student_profiles_casdoor_user
			   ON student_profiles(casdoor_user) WHERE casdoor_user <> ''`,
		},
	},
	{
		version: 3,
		name:    "学生设备登记",
		// 设备登记只用于账号中心展示与辅助排查，不是认证因子，
		// 也不承担会话吊销职责。同一学生对同一设备只保留一条记录，
		// 重复上报时更新最后活跃时间与展示字段。
		stmts: []string{
			`CREATE TABLE IF NOT EXISTS student_devices (
				id           TEXT PRIMARY KEY,
				student_id   TEXT NOT NULL,
				device_id    TEXT NOT NULL,
				device_name  TEXT NOT NULL DEFAULT '',
				platform     TEXT NOT NULL DEFAULT '',
				app_version  TEXT NOT NULL DEFAULT '',
				created_at   TEXT NOT NULL,
				last_seen_at TEXT NOT NULL,
				FOREIGN KEY (student_id) REFERENCES student_profiles(student_id) ON DELETE CASCADE,
				UNIQUE (student_id, device_id)
			)`,
			`CREATE INDEX IF NOT EXISTS idx_student_devices_student_last_seen
			   ON student_devices(student_id, last_seen_at DESC)`,
		},
	},
	{
		version: 4,
		name:    "账号 uid 与身份映射",
		// uid 直接取账号中心用户的内部 Id（OIDC 令牌的 sub），是本地唯一的不可变主键。
		// student_profiles 保留既有列与主键，仅追加 uid、is_primary、stage、status、
		// verified_at 五列；同一 uid 可拥有多条学籍档案（升学换学号），但同一时刻
		// 只能有一条 is_primary=1。原 casdoor_user 唯一索引改由 users 表承担，
		// 因为同一账号在多条档案里会重复出现。
		stmts: []string{
			`CREATE TABLE IF NOT EXISTS users (
				uid          TEXT PRIMARY KEY,
				casdoor_user TEXT NOT NULL DEFAULT '',
				status       TEXT NOT NULL DEFAULT 'pending_verify',
				merged_into  TEXT NOT NULL DEFAULT '',
				created_at   TEXT NOT NULL,
				updated_at   TEXT NOT NULL
			)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_users_casdoor_user
			   ON users(casdoor_user) WHERE casdoor_user <> ''`,
			`CREATE TABLE IF NOT EXISTS user_identities (
				id         INTEGER PRIMARY KEY AUTOINCREMENT,
				uid        TEXT NOT NULL,
				provider   TEXT NOT NULL,
				identifier TEXT NOT NULL,
				bound_at   TEXT NOT NULL,
				UNIQUE (provider, identifier)
			)`,
			`CREATE INDEX IF NOT EXISTS idx_user_identities_uid ON user_identities(uid)`,
			`CREATE TABLE IF NOT EXISTS identity_audit_logs (
				id          INTEGER PRIMARY KEY AUTOINCREMENT,
				action      TEXT NOT NULL,
				from_uid    TEXT NOT NULL DEFAULT '',
				to_uid      TEXT NOT NULL DEFAULT '',
				provider    TEXT NOT NULL DEFAULT '',
				identifier  TEXT NOT NULL DEFAULT '',
				student_id  TEXT NOT NULL DEFAULT '',
				detail_json TEXT NOT NULL DEFAULT '{}',
				created_at  TEXT NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_identity_audit_logs_student
			   ON identity_audit_logs(student_id, created_at DESC)`,
			`ALTER TABLE student_profiles ADD COLUMN uid TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE student_profiles ADD COLUMN is_primary INTEGER NOT NULL DEFAULT 1`,
			`ALTER TABLE student_profiles ADD COLUMN stage TEXT NOT NULL DEFAULT 'undergraduate'`,
			`ALTER TABLE student_profiles ADD COLUMN status TEXT NOT NULL DEFAULT 'active'`,
			`ALTER TABLE student_profiles ADD COLUMN verified_at TEXT NOT NULL DEFAULT ''`,
			`DROP INDEX IF EXISTS idx_student_profiles_casdoor_user`,
			`CREATE INDEX IF NOT EXISTS idx_student_profiles_uid ON student_profiles(uid)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_student_profiles_primary
			   ON student_profiles(uid) WHERE uid <> '' AND is_primary = 1`,
			`UPDATE student_profiles SET verified_at = last_login_at WHERE verified_at = ''`,
		},
	},
}

// Migrate 按版本号顺序执行建表语句，已执行的版本会跳过。
func Migrate(ctx context.Context, handle *sql.DB) error {
	if _, err := handle.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		name       TEXT NOT NULL,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("创建 version 表失败: %w", err)
	}

	applied := make(map[int]struct{})
	rows, err := handle.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return fmt.Errorf("查询已执行版本失败: %w", err)
	}
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			rows.Close()
			return fmt.Errorf("读取版本号失败: %w", err)
		}
		applied[version] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("遍历版本号失败: %w", err)
	}
	rows.Close()

	for _, migration := range migrations {
		if _, done := applied[migration.version]; done {
			continue
		}
		tx, err := handle.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("开启事务失败: %w", err)
		}
		for _, stmt := range migration.stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				tx.Rollback()
				return fmt.Errorf("执行迁移 %d(%s) 失败: %w", migration.version, migration.name, err)
			}
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`,
			migration.version, migration.name, NowText(),
		); err != nil {
			tx.Rollback()
			return fmt.Errorf("记录迁移 %d 失败: %w", migration.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("提交迁移 %d 失败: %w", migration.version, err)
		}
	}
	return nil
}

// NowText 返回 UTC 时间的 RFC3339 文本，全库时间字段统一使用该格式。
func NowText() string {
	return nowText()
}
