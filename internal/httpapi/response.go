package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// 业务错误码，前端按此字段做统一提示。
const (
	codeInvalidRequest = "invalid_request"
	codeUnauthorized   = "unauthorized"
	codeForbidden      = "forbidden"
	codeNotFound       = "not_found"
	codeConflict       = "conflict"
	codeRateLimited    = "rate_limited"
	codeUpstreamFailed = "upstream_failed"
	codeInternal       = "internal_error"
	// codeVerificationRequired 表示会话尚未绑定学号，需要先完成补认证。
	// 保留旧值用于兼容既有前端与调用方。
	codeVerificationRequired = "verification_required"
	// codeNeedBindStudentID 表示 bind_only 会话访问了业务接口，需要先绑定学号。
	codeNeedBindStudentID = "NEED_BIND_STUDENT_ID"
	// codeStudentIDAlreadyBound 表示学号已被其他账号占用或已绑定同类型登录方式。
	codeStudentIDAlreadyBound = "STUDENT_ID_ALREADY_BOUND"
)

const maxBodyBytes = 1 << 20

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type envelope struct {
	OK    bool       `json:"ok"`
	Data  any        `json:"data,omitempty"`
	Error *errorBody `json:"error,omitempty"`
}

func respondOK(c *gin.Context, data any) {
	c.JSON(http.StatusOK, envelope{OK: true, Data: data})
}

func respondCreated(c *gin.Context, data any) {
	c.JSON(http.StatusCreated, envelope{OK: true, Data: data})
}

func respondError(c *gin.Context, status int, code, message string) {
	c.AbortWithStatusJSON(status, envelope{OK: false, Error: &errorBody{Code: code, Message: message}})
}

// bindJSON 限制请求体大小并拒绝未知字段，避免脏数据进入业务层。
func bindJSON(c *gin.Context, target any) error {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBodyBytes)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(target); err != nil {
		return errors.New("请求体格式错误")
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return errors.New("请求体只能包含一个 JSON 对象")
	}
	return nil
}

func clientIP(c *gin.Context) string {
	ip := strings.TrimSpace(c.ClientIP())
	if ip == "" {
		return "unknown"
	}
	return ip
}
