package store

import (
	"context"
	"errors"
	"testing"
)

// seedDeviceOwner 为设备测试准备一条学生档案，满足外键约束。
func seedDeviceOwner(t *testing.T, dataStore *Store, studentID string) {
	t.Helper()
	if _, _, err := dataStore.UpsertProfile(context.Background(),
		studentID, studentID, studentID+"@njust.edu.cn", studentID); err != nil {
		t.Fatalf("创建测试档案失败: %v", err)
	}
}

func TestUpsertDeviceIsIdempotent(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)
	seedDeviceOwner(t, dataStore, "2026000001")

	first, err := dataStore.UpsertDevice(ctx, "2026000001", "device-0001", "旧设备名", "android", "1.0.0")
	if err != nil {
		t.Fatalf("首次登记设备失败: %v", err)
	}
	if first.ID == "" || first.CreatedAt == "" || first.LastSeenAt == "" {
		t.Fatalf("首次登记结果不完整: %+v", first)
	}

	// 固定旧时间戳，验证重复上报只刷新 last_seen_at，保留 id 与 created_at。
	if _, err := dataStore.DB().ExecContext(ctx,
		`UPDATE student_devices SET created_at = '2026-01-01T00:00:00Z', last_seen_at = '2026-01-01T00:00:00Z' WHERE id = ?`,
		first.ID,
	); err != nil {
		t.Fatalf("改写测试时间戳失败: %v", err)
	}

	second, err := dataStore.UpsertDevice(ctx, "2026000001", "device-0001", "新设备名", "ios", "2.0.0")
	if err != nil {
		t.Fatalf("再次登记设备失败: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("重复登记不应更换记录 id: %s -> %s", first.ID, second.ID)
	}
	if second.CreatedAt != "2026-01-01T00:00:00Z" {
		t.Fatalf("重复登记不应改写创建时间，实际: %s", second.CreatedAt)
	}
	if second.LastSeenAt == "2026-01-01T00:00:00Z" {
		t.Fatal("重复登记应刷新最后活跃时间")
	}
	if second.DeviceName != "新设备名" || second.Platform != "ios" || second.AppVersion != "2.0.0" {
		t.Fatalf("重复登记未更新展示字段: %+v", second)
	}

	devices, err := dataStore.ListDevices(ctx, "2026000001")
	if err != nil {
		t.Fatalf("读取设备列表失败: %v", err)
	}
	if len(devices) != 1 {
		t.Fatalf("同一设备应只保留一条记录，实际 %d 条", len(devices))
	}
}

func TestListDevicesNewestFirst(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)
	seedDeviceOwner(t, dataStore, "2026000001")

	older, err := dataStore.UpsertDevice(ctx, "2026000001", "device-older", "旧设备", "android", "1.0.0")
	if err != nil {
		t.Fatalf("登记旧设备失败: %v", err)
	}
	newer, err := dataStore.UpsertDevice(ctx, "2026000001", "device-newer", "新设备", "ios", "2.0.0")
	if err != nil {
		t.Fatalf("登记新设备失败: %v", err)
	}

	// 直接固定时间戳，避免 RFC3339 秒级精度导致顺序断言不稳定。
	if _, err := dataStore.DB().ExecContext(ctx,
		`UPDATE student_devices SET last_seen_at = CASE id WHEN ? THEN '2026-01-01T00:00:00Z' ELSE '2026-02-01T00:00:00Z' END`,
		older.ID,
	); err != nil {
		t.Fatalf("改写测试时间戳失败: %v", err)
	}

	devices, err := dataStore.ListDevices(ctx, "2026000001")
	if err != nil {
		t.Fatalf("读取设备列表失败: %v", err)
	}
	if len(devices) != 2 {
		t.Fatalf("设备数量错误: %d", len(devices))
	}
	if devices[0].ID != newer.ID || devices[1].ID != older.ID {
		t.Fatalf("设备未按最后活跃时间倒序: %+v", devices)
	}

	// 其他学生看不到这些设备。
	if others, err := dataStore.ListDevices(ctx, "2026000002"); err != nil || len(others) != 0 {
		t.Fatalf("其他学生设备列表应为空，实际: %v %v", others, err)
	}
}

func TestDeleteDeviceOnlyOwn(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)
	seedDeviceOwner(t, dataStore, "2026000001")
	seedDeviceOwner(t, dataStore, "2026000002")

	device, err := dataStore.UpsertDevice(ctx, "2026000001", "device-0001", "手机", "android", "1.0.0")
	if err != nil {
		t.Fatalf("登记设备失败: %v", err)
	}

	// 其他学生不能删除该设备。
	if err := dataStore.DeleteDevice(ctx, "2026000002", device.ID); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("删除他人设备应返回 ErrDeviceNotFound，实际: %v", err)
	}
	devices, err := dataStore.ListDevices(ctx, "2026000001")
	if err != nil || len(devices) != 1 {
		t.Fatalf("他人删除请求不应影响设备记录: %v %v", devices, err)
	}

	// 本人可以删除，重复删除返回 ErrDeviceNotFound。
	if err := dataStore.DeleteDevice(ctx, "2026000001", device.ID); err != nil {
		t.Fatalf("删除本人设备失败: %v", err)
	}
	if devices, err := dataStore.ListDevices(ctx, "2026000001"); err != nil || len(devices) != 0 {
		t.Fatalf("删除后设备列表应为空: %v %v", devices, err)
	}
	if err := dataStore.DeleteDevice(ctx, "2026000001", device.ID); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("重复删除应返回 ErrDeviceNotFound，实际: %v", err)
	}
}

func TestUpsertDeviceValidatesInput(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)
	seedDeviceOwner(t, dataStore, "2026000001")

	if _, err := dataStore.UpsertDevice(ctx, "2026000001", "   ", "", "", ""); err == nil {
		t.Fatal("空设备标识应被拒绝")
	}
	if _, err := dataStore.UpsertDevice(ctx, "  ", "device-0001", "", "", ""); err == nil {
		t.Fatal("空学号应被拒绝")
	}
	// 未建档学号不满足外键约束。
	if _, err := dataStore.UpsertDevice(ctx, "2026000002", "device-0001", "", "", ""); err == nil {
		t.Fatal("未建档学号不应写入设备记录")
	}
}

func TestStudentDevicesCascadeOnProfileDelete(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)
	seedDeviceOwner(t, dataStore, "2026000001")

	if _, err := dataStore.UpsertDevice(ctx, "2026000001", "device-0001", "", "", ""); err != nil {
		t.Fatalf("登记设备失败: %v", err)
	}
	if _, err := dataStore.DB().ExecContext(ctx,
		`DELETE FROM student_profiles WHERE student_id = ?`, "2026000001",
	); err != nil {
		t.Fatalf("删除档案失败: %v", err)
	}
	devices, err := dataStore.ListDevices(ctx, "2026000001")
	if err != nil {
		t.Fatalf("读取设备列表失败: %v", err)
	}
	if len(devices) != 0 {
		t.Fatalf("档案删除后设备应级联删除，实际 %d 条", len(devices))
	}
}
