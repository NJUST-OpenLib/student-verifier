package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/njust-store/student-verifier/internal/db"
)

const deviceColumns = `id, student_id, device_id, device_name, platform, app_version, created_at, last_seen_at`

// Device 是一名学生登记过的一台应用设备。
// 设备记录仅用于账号中心展示与问题排查，不是认证因子，
// 也不承担会话管理或吊销职责。
type Device struct {
	ID         string `json:"id"`
	StudentID  string `json:"-"`
	DeviceID   string `json:"deviceId"`
	DeviceName string `json:"deviceName"`
	Platform   string `json:"platform"`
	AppVersion string `json:"appVersion"`
	CreatedAt  string `json:"createdAt"`
	LastSeenAt string `json:"lastSeenAt"`
}

// UpsertDevice 按 (学号, 设备标识) 登记设备，重复上报时更新展示字段与最后活跃时间。
// 首次登记时生成的记录 id 与创建时间在后续上报中保持不变。
func (s *Store) UpsertDevice(ctx context.Context, studentID, deviceID, name, platform, appVersion string) (Device, error) {
	studentID = strings.TrimSpace(studentID)
	deviceID = strings.TrimSpace(deviceID)
	if studentID == "" {
		return Device{}, errors.New("学号不能为空")
	}
	if deviceID == "" {
		return Device{}, errors.New("设备标识不能为空")
	}

	id, err := newDeviceRecordID()
	if err != nil {
		return Device{}, err
	}

	now := db.NowText()
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO student_devices
			(id, student_id, device_id, device_name, platform, app_version, created_at, last_seen_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(student_id, device_id) DO UPDATE SET
			device_name = excluded.device_name,
			platform = excluded.platform,
			app_version = excluded.app_version,
			last_seen_at = excluded.last_seen_at`,
		id, studentID, deviceID, name, platform, appVersion, now, now,
	); err != nil {
		return Device{}, fmt.Errorf("写入设备记录失败: %w", err)
	}

	return s.getDevice(ctx, studentID, deviceID)
}

// ListDevices 返回指定学生登记的全部设备，最近活跃的在前。
func (s *Store) ListDevices(ctx context.Context, studentID string) ([]Device, error) {
	studentID = strings.TrimSpace(studentID)
	if studentID == "" {
		return []Device{}, nil
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT `+deviceColumns+`
		 FROM student_devices
		 WHERE student_id = ?
		 ORDER BY last_seen_at DESC, created_at DESC, id ASC`, studentID,
	)
	if err != nil {
		return nil, fmt.Errorf("查询设备列表失败: %w", err)
	}
	defer rows.Close()

	devices := make([]Device, 0, 4)
	for rows.Next() {
		device, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		devices = append(devices, device)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历设备列表失败: %w", err)
	}
	return devices, nil
}

// DeleteDevice 删除当前学生名下的一台设备；记录不存在或不属于该学生时返回 ErrDeviceNotFound。
func (s *Store) DeleteDevice(ctx context.Context, studentID, id string) error {
	result, err := s.db.ExecContext(ctx,
		`DELETE FROM student_devices WHERE student_id = ? AND id = ?`,
		strings.TrimSpace(studentID), strings.TrimSpace(id),
	)
	if err != nil {
		return fmt.Errorf("删除设备记录失败: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("读取删除结果失败: %w", err)
	}
	if affected == 0 {
		return ErrDeviceNotFound
	}
	return nil
}

func (s *Store) getDevice(ctx context.Context, studentID, deviceID string) (Device, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+deviceColumns+` FROM student_devices WHERE student_id = ? AND device_id = ?`,
		studentID, deviceID,
	)
	return scanDevice(row)
}

// deviceScanner 同时兼容 *sql.Row 与 *sql.Rows。
type deviceScanner interface {
	Scan(dest ...any) error
}

func scanDevice(scanner deviceScanner) (Device, error) {
	var device Device
	if err := scanner.Scan(
		&device.ID, &device.StudentID, &device.DeviceID, &device.DeviceName,
		&device.Platform, &device.AppVersion, &device.CreatedAt, &device.LastSeenAt,
	); err != nil {
		if isNoRows(err) {
			return Device{}, ErrDeviceNotFound
		}
		return Device{}, fmt.Errorf("读取设备记录失败: %w", err)
	}
	return device, nil
}

// newDeviceRecordID 生成设备记录主键，与设备标识解耦，避免客户端标识直接作为主键。
func newDeviceRecordID() (string, error) {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("生成设备记录标识失败: %w", err)
	}
	return hex.EncodeToString(buffer), nil
}
