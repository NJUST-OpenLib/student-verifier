package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/njust-store/student-verifier/internal/store"
)

const (
	// 设备登记字段边界。设备标识由客户端生成并在同一设备上长期复用，
	// 这里只限制长度与安全字符，避免脏数据进入登记表。
	minDeviceIDLength  = 8
	maxDeviceIDLength  = 128
	maxDeviceNameRunes = 64
	maxPlatformRunes   = 32
	maxAppVersionRunes = 32
)

// deviceIDPattern 限定设备标识为 URL、日志与界面都友好的安全字符。
var deviceIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)

// campusLoginInput 是校园直登的入参：票据字段沿用 ticketInput，
// 设备字段可选，只用于学生设备登记，不作为认证因子。
type campusLoginInput struct {
	ticketInput
	DeviceID   string `json:"deviceId"`
	DeviceName string `json:"deviceName"`
	Platform   string `json:"platform"`
	AppVersion string `json:"appVersion"`
}

// deviceInput 是设备登记接口的入参。
type deviceInput struct {
	DeviceID   string `json:"deviceId"`
	DeviceName string `json:"deviceName"`
	Platform   string `json:"platform"`
	AppVersion string `json:"appVersion"`
}

// deviceRegistration 是校验并截断后的设备登记信息。
type deviceRegistration struct {
	Registrable bool
	DeviceID    string
	DeviceName  string
	Platform    string
	AppVersion  string
}

// optionalDevice 解析校园直登中可选的设备字段。
// 未提供 deviceId 表示本次不登记设备；提供了但格式非法则返回错误。
func (in campusLoginInput) optionalDevice() (deviceRegistration, error) {
	if strings.TrimSpace(in.DeviceID) == "" {
		return deviceRegistration{}, nil
	}
	return normalizeDevice(deviceInput{
		DeviceID:   in.DeviceID,
		DeviceName: in.DeviceName,
		Platform:   in.Platform,
		AppVersion: in.AppVersion,
	})
}

// device 校验设备登记接口的入参，deviceId 为必填。
func (in deviceInput) device() (deviceRegistration, error) {
	if strings.TrimSpace(in.DeviceID) == "" {
		return deviceRegistration{}, errors.New("缺少 deviceId")
	}
	return normalizeDevice(in)
}

func normalizeDevice(in deviceInput) (deviceRegistration, error) {
	deviceID := strings.TrimSpace(in.DeviceID)
	if len(deviceID) < minDeviceIDLength || len(deviceID) > maxDeviceIDLength {
		return deviceRegistration{}, fmt.Errorf("deviceId 长度需为 %d 到 %d 个字符", minDeviceIDLength, maxDeviceIDLength)
	}
	if !deviceIDPattern.MatchString(deviceID) {
		return deviceRegistration{}, errors.New("deviceId 只能包含字母、数字与 . _ : -")
	}
	return deviceRegistration{
		Registrable: true,
		DeviceID:    deviceID,
		DeviceName:  truncateDeviceText(in.DeviceName, maxDeviceNameRunes),
		Platform:    truncateDeviceText(in.Platform, maxPlatformRunes),
		AppVersion:  truncateDeviceText(in.AppVersion, maxAppVersionRunes),
	}, nil
}

// truncateDeviceText 去除首尾空白并按字符数截断，避免截坏多字节字符。
func truncateDeviceText(value string, limit int) string {
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	return string([]rune(value)[:limit])
}

// listDevices 返回当前学生登记的设备列表，最近活跃的在前。
func (h *Handlers) listDevices(c *gin.Context) {
	devices, err := h.store.ListDevices(c.Request.Context(), c.GetString(contextStudentID))
	if err != nil {
		h.internalError(c, "读取设备列表失败", err)
		return
	}
	respondOK(c, map[string]any{"items": devices})
}

// upsertDevice 登记或更新当前学生的一台设备。
// 设备记录仅用于展示，不参与认证，也不触发会话吊销。
func (h *Handlers) upsertDevice(c *gin.Context) {
	var req deviceInput
	if err := bindJSON(c, &req); err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}

	device, err := req.device()
	if err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}

	record, err := h.store.UpsertDevice(c.Request.Context(), c.GetString(contextStudentID),
		device.DeviceID, device.DeviceName, device.Platform, device.AppVersion)
	if err != nil {
		h.internalError(c, "登记设备失败", err)
		return
	}
	respondOK(c, map[string]any{"device": record})
}

// deleteDevice 删除当前学生名下的一台设备记录，不存在或不属于本人时返回 404。
func (h *Handlers) deleteDevice(c *gin.Context) {
	studentID := c.GetString(contextStudentID)
	id := strings.TrimSpace(c.Param("id"))
	if err := h.store.DeleteDevice(c.Request.Context(), studentID, id); err != nil {
		if errors.Is(err, store.ErrDeviceNotFound) {
			respondError(c, http.StatusNotFound, codeNotFound, "设备记录不存在")
			return
		}
		h.internalError(c, "删除设备记录失败", err)
		return
	}
	respondOK(c, map[string]any{"deleted": true})
}

// registerDevice 记录本次登录使用的设备。
// 设备登记只是展示数据，失败只记录告警，绝不阻断登录。
func (h *Handlers) registerDevice(ctx context.Context, c *gin.Context, studentID string, device deviceRegistration) {
	if !device.Registrable {
		return
	}
	if _, err := h.store.UpsertDevice(ctx, studentID,
		device.DeviceID, device.DeviceName, device.Platform, device.AppVersion); err != nil {
		h.log.Warn("登记登录设备失败，已跳过",
			"student_id", studentID,
			"error", err.Error(),
			"request_id", c.GetString(contextRequestID),
		)
	}
}
