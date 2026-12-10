package httpapi

import (
	"io/fs"
	"net/http"

	"github.com/gin-gonic/gin"
)

// indexPage 返回内嵌的前端单页。
// 资源缺失时返回错误提示，避免返回空白页难以定位。
func (h *Handlers) indexPage(assets fs.FS) gin.HandlerFunc {
	return func(c *gin.Context) {
		content, err := fs.ReadFile(assets, "index.html")
		if err != nil {
			h.log.Error("读取前端资源失败", "error", err.Error())
			respondError(c, http.StatusInternalServerError, codeInternal, "前端资源不可用")
			return
		}
		c.Header("Cache-Control", "no-cache")
		c.Data(http.StatusOK, "text/html; charset=utf-8", content)
	}
}
