package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/njust-store/student-verifier/internal/auth"
)

// deviceData 是设备接口响应的测试视图。
type deviceData struct {
	ID         string `json:"id"`
	DeviceID   string `json:"deviceId"`
	DeviceName string `json:"deviceName"`
	Platform   string `json:"platform"`
	AppVersion string `json:"appVersion"`
	CreatedAt  string `json:"createdAt"`
	LastSeenAt string `json:"lastSeenAt"`
}

// pendingTestToken 直接签发待补认证会话令牌，用于验证学生接口的 403 拦截。
func pendingTestToken(t *testing.T, env *testEnv) string {
	t.Helper()
	token, _, err := env.issuer.IssueSession(auth.Session{
		CasdoorUser: "wechat_pending",
		Role:        auth.RolePending,
	}, time.Hour)
	if err != nil {
		t.Fatalf("签发待补认证令牌失败: %v", err)
	}
	return token
}

func listDevicesForTest(t *testing.T, env *testEnv, token string) []deviceData {
	t.Helper()
	status, response := call(t, env.router, http.MethodGet, "/api/user/devices", nil, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("读取设备列表失败，状态码 %d，错误 %+v", status, response.Error)
	}
	var data struct {
		Items []deviceData `json:"items"`
	}
	if err := json.Unmarshal(response.Data, &data); err != nil {
		t.Fatalf("解析设备列表失败: %v", err)
	}
	return data.Items
}

func TestDeviceEndpointsRequireToken(t *testing.T) {
	env := newTestEnv(t)

	cases := []struct {
		method string
		path   string
		body   any
	}{
		{method: http.MethodGet, path: "/api/user/devices"},
		{method: http.MethodPost, path: "/api/user/devices",
			body: map[string]string{"deviceId": "test-device-0001"}},
		{method: http.MethodDelete, path: "/api/user/devices/any-id"},
	}
	for _, testCase := range cases {
		status, response := call(t, env.router, testCase.method, testCase.path, testCase.body, "")
		if status != http.StatusUnauthorized {
			t.Fatalf("%s %s 缺少令牌应返回 401，实际 %d", testCase.method, testCase.path, status)
		}
		if response.Error == nil || response.Error.Code != codeUnauthorized {
			t.Fatalf("%s %s 错误码错误: %+v", testCase.method, testCase.path, response.Error)
		}
	}
}

func TestDeviceEndpointsRejectPendingSession(t *testing.T) {
	env := newTestEnv(t)
	token := pendingTestToken(t, env)

	cases := []struct {
		method string
		path   string
		body   any
	}{
		{method: http.MethodGet, path: "/api/user/devices"},
		{method: http.MethodPost, path: "/api/user/devices",
			body: map[string]string{"deviceId": "test-device-0001"}},
		{method: http.MethodDelete, path: "/api/user/devices/any-id"},
	}
	for _, testCase := range cases {
		status, response := call(t, env.router, testCase.method, testCase.path, testCase.body, token)
		if status != http.StatusForbidden {
			t.Fatalf("%s %s 待补认证会话应返回 403，实际 %d", testCase.method, testCase.path, status)
		}
		if response.Error == nil || response.Error.Code != codeVerificationRequired {
			t.Fatalf("%s %s 错误码错误: %+v", testCase.method, testCase.path, response.Error)
		}
	}
}

func TestDeviceCRUD(t *testing.T) {
	env := newTestEnv(t)
	token, _ := login(t, env.router, "ST-student")

	if items := listDevicesForTest(t, env, token); len(items) != 0 {
		t.Fatalf("初始设备列表应为空，实际 %d 条", len(items))
	}

	// 登记设备。
	status, response := call(t, env.router, http.MethodPost, "/api/user/devices", map[string]string{
		"deviceId":   "test-device-0001",
		"deviceName": "Pixel 9",
		"platform":   "android",
		"appVersion": "1.2.3",
	}, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("登记设备失败，状态码 %d，错误 %+v", status, response.Error)
	}
	var created struct {
		Device deviceData `json:"device"`
	}
	if err := json.Unmarshal(response.Data, &created); err != nil {
		t.Fatalf("解析登记响应失败: %v", err)
	}
	if created.Device.ID == "" || created.Device.CreatedAt == "" || created.Device.LastSeenAt == "" {
		t.Fatalf("设备记录不完整: %+v", created.Device)
	}
	if created.Device.DeviceID != "test-device-0001" || created.Device.DeviceName != "Pixel 9" ||
		created.Device.Platform != "android" || created.Device.AppVersion != "1.2.3" {
		t.Fatalf("设备字段错误: %+v", created.Device)
	}

	items := listDevicesForTest(t, env, token)
	if len(items) != 1 || items[0].ID != created.Device.ID {
		t.Fatalf("设备列表内容错误: %+v", items)
	}

	// 同一设备重复上报只更新展示字段，不新增记录。
	status, response = call(t, env.router, http.MethodPost, "/api/user/devices", map[string]string{
		"deviceId":   "test-device-0001",
		"deviceName": "Pixel 9 Pro",
		"platform":   "harmony",
		"appVersion": "2.0.0",
	}, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("重复登记设备失败，状态码 %d，错误 %+v", status, response.Error)
	}
	var updated struct {
		Device deviceData `json:"device"`
	}
	if err := json.Unmarshal(response.Data, &updated); err != nil {
		t.Fatalf("解析重复登记响应失败: %v", err)
	}
	if updated.Device.ID != created.Device.ID {
		t.Fatalf("重复登记不应更换记录 id: %s -> %s", created.Device.ID, updated.Device.ID)
	}
	if updated.Device.DeviceName != "Pixel 9 Pro" || updated.Device.Platform != "harmony" ||
		updated.Device.AppVersion != "2.0.0" {
		t.Fatalf("重复登记未更新展示字段: %+v", updated.Device)
	}
	if items := listDevicesForTest(t, env, token); len(items) != 1 {
		t.Fatalf("同一设备应只保留一条记录，实际 %d 条", len(items))
	}

	// 超长展示字段按字符数截断。
	status, response = call(t, env.router, http.MethodPost, "/api/user/devices", map[string]string{
		"deviceId":   "test-device-0002",
		"deviceName": strings.Repeat("设", maxDeviceNameRunes+5),
		"platform":   strings.Repeat("p", maxPlatformRunes+5),
		"appVersion": strings.Repeat("v", maxAppVersionRunes+5),
	}, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("超长字段登记失败，状态码 %d，错误 %+v", status, response.Error)
	}
	var truncated struct {
		Device deviceData `json:"device"`
	}
	if err := json.Unmarshal(response.Data, &truncated); err != nil {
		t.Fatalf("解析截断响应失败: %v", err)
	}
	if len([]rune(truncated.Device.DeviceName)) != maxDeviceNameRunes {
		t.Fatalf("设备名未按字符数截断: %d", len([]rune(truncated.Device.DeviceName)))
	}
	if len(truncated.Device.Platform) != maxPlatformRunes || len(truncated.Device.AppVersion) != maxAppVersionRunes {
		t.Fatalf("平台或版本未截断: %+v", truncated.Device)
	}

	// 非法设备标识被拒绝。
	invalidIDs := []string{
		"",
		"short",
		strings.Repeat("a", maxDeviceIDLength+1),
		"包含中文的设备标识",
		"has space id",
	}
	for _, deviceID := range invalidIDs {
		status, response := call(t, env.router, http.MethodPost, "/api/user/devices",
			map[string]string{"deviceId": deviceID}, token)
		if status != http.StatusBadRequest {
			t.Fatalf("非法 deviceId %q 应返回 400，实际 %d", deviceID, status)
		}
		if response.Error == nil || response.Error.Code != codeInvalidRequest {
			t.Fatalf("非法 deviceId %q 错误码错误: %+v", deviceID, response.Error)
		}
	}

	// 其他学生的设备不可删除。
	adminToken, _ := login(t, env.router, "ST-good")
	status, response = call(t, env.router, http.MethodPost, "/api/user/devices", map[string]string{
		"deviceId": "admin-device-0001",
	}, adminToken)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("管理员登记设备失败，状态码 %d，错误 %+v", status, response.Error)
	}
	var adminCreated struct {
		Device deviceData `json:"device"`
	}
	if err := json.Unmarshal(response.Data, &adminCreated); err != nil {
		t.Fatalf("解析管理员设备失败: %v", err)
	}
	status, response = call(t, env.router, http.MethodDelete, "/api/user/devices/"+adminCreated.Device.ID, nil, token)
	if status != http.StatusNotFound {
		t.Fatalf("删除他人设备应返回 404，实际 %d", status)
	}
	if response.Error == nil || response.Error.Code != codeNotFound {
		t.Fatalf("删除他人设备错误码错误: %+v", response.Error)
	}
	if items := listDevicesForTest(t, env, adminToken); len(items) != 1 {
		t.Fatalf("他人删除请求不应影响设备记录，实际 %d 条", len(items))
	}

	// 本人设备可删除，重复删除返回 404。
	status, response = call(t, env.router, http.MethodDelete, "/api/user/devices/"+created.Device.ID, nil, token)
	if status != http.StatusOK || !response.OK {
		t.Fatalf("删除设备失败，状态码 %d，错误 %+v", status, response.Error)
	}
	var deleted struct {
		Deleted bool `json:"deleted"`
	}
	if err := json.Unmarshal(response.Data, &deleted); err != nil {
		t.Fatalf("解析删除响应失败: %v", err)
	}
	if !deleted.Deleted {
		t.Fatal("删除响应缺少 deleted=true")
	}

	status, response = call(t, env.router, http.MethodDelete, "/api/user/devices/"+created.Device.ID, nil, token)
	if status != http.StatusNotFound || response.Error == nil || response.Error.Code != codeNotFound {
		t.Fatalf("重复删除应返回 404 not_found，实际 %d %+v", status, response.Error)
	}
}

func TestCampusLoginRegistersDevice(t *testing.T) {
	env := newTestEnv(t)

	status, response := call(t, env.router, http.MethodPost, "/api/auth/campus-login", map[string]string{
		"ticket":     "ST-good",
		"service":    "https://bkjw.njust.edu.cn/index",
		"deviceId":   "campus-device-0001",
		"deviceName": "Xiaomi 14",
		"platform":   "android",
		"appVersion": "2.1.0",
	}, "")
	if status != http.StatusOK || !response.OK {
		t.Fatalf("携带设备字段登录失败，状态码 %d，错误 %+v", status, response.Error)
	}
	var data map[string]any
	if err := json.Unmarshal(response.Data, &data); err != nil {
		t.Fatalf("解析登录响应失败: %v", err)
	}
	if token, _ := data["token"].(string); token == "" {
		t.Fatal("登录响应缺少 token")
	}

	devices, err := env.store.ListDevices(context.Background(), testAdminID)
	if err != nil {
		t.Fatalf("读取登录设备失败: %v", err)
	}
	if len(devices) != 1 {
		t.Fatalf("登录后应登记一台设备，实际 %d 台", len(devices))
	}
	device := devices[0]
	if device.DeviceID != "campus-device-0001" || device.DeviceName != "Xiaomi 14" ||
		device.Platform != "android" || device.AppVersion != "2.1.0" {
		t.Fatalf("登录设备字段错误: %+v", device)
	}
}

func TestCampusLoginWithoutDeviceFields(t *testing.T) {
	env := newTestEnv(t)
	login(t, env.router, "ST-student")

	devices, err := env.store.ListDevices(context.Background(), "2026000002")
	if err != nil {
		t.Fatalf("读取设备列表失败: %v", err)
	}
	if len(devices) != 0 {
		t.Fatalf("未提供设备字段时不应登记设备，实际 %d 台", len(devices))
	}
}

func TestCampusLoginRejectsInvalidDeviceID(t *testing.T) {
	env := newTestEnv(t)

	status, response := call(t, env.router, http.MethodPost, "/api/auth/campus-login", map[string]string{
		"ticket":   "ST-good",
		"service":  "https://bkjw.njust.edu.cn/index",
		"deviceId": "short",
	}, "")
	if status != http.StatusBadRequest {
		t.Fatalf("非法 deviceId 应返回 400，实际 %d", status)
	}
	if response.Error == nil || response.Error.Code != codeInvalidRequest {
		t.Fatalf("错误码错误: %+v", response.Error)
	}

	// 校验失败发生在票据核销之前，同一票据仍可正常登录。
	login(t, env.router, "ST-good")
}

func TestCampusLoginToleratesDeviceRegistrationFailure(t *testing.T) {
	env := newTestEnv(t)
	login(t, env.router, "ST-good")

	// 删除设备表，模拟设备登记写入失败；登录本身必须仍然成功。
	if _, err := env.store.DB().ExecContext(context.Background(), `DROP TABLE student_devices`); err != nil {
		t.Fatalf("删除设备表失败: %v", err)
	}

	status, response := call(t, env.router, http.MethodPost, "/api/auth/campus-login", map[string]string{
		"ticket":     "ST-good-second",
		"service":    "https://bkjw.njust.edu.cn/index",
		"deviceId":   "campus-device-0002",
		"deviceName": "iPad",
		"platform":   "ios",
		"appVersion": "3.0.0",
	}, "")
	if status != http.StatusOK || !response.OK {
		t.Fatalf("设备登记失败不应阻断登录，状态码 %d，错误 %+v", status, response.Error)
	}
	var data map[string]any
	if err := json.Unmarshal(response.Data, &data); err != nil {
		t.Fatalf("解析登录响应失败: %v", err)
	}
	if token, _ := data["token"].(string); token == "" {
		t.Fatal("设备登记失败时仍应返回登录令牌")
	}
}
