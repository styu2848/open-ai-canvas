package handler

import (
	"net/http"

	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
)

// RegisterComfyUIRoutes 是管理端「模型与渠道 · ComfyUI 服务」的支撑接口：
// 解析粘贴进来的工作流 JSON、探测服务器可达性。生成执行仍走渠道模型 + 工作流 Provider，
// 这里不引入第二条执行路径。
func RegisterComfyUIRoutes(r *gin.RouterGroup, svc *service.Service) {
	r.POST("/comfyui/parse-workflow", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		if err := svc.RequireAdmin(user); err != nil {
			failService(c, err)
			return
		}
		// ComfyUI 的 API 格式节点图通常几 KB，复杂工作流可到几百 KB。
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
		var req service.ComfyUIWorkflowParseRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		result, err := svc.ParseComfyUIWorkflow(req)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})
	r.POST("/comfyui/probe", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		if err := svc.RequireAdmin(user); err != nil {
			failService(c, err)
			return
		}
		var req service.ComfyUIProbeRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		result, err := svc.ProbeComfyUIServer(c.Request.Context(), req)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})
}
