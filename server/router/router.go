package router

import (
	"fmt"
	"net/http"
	"runtime/debug"

	"github.com/gin-gonic/gin"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
	"go.uber.org/zap"

	"groveone/server/internal/checkout"
	"groveone/server/middleware"
)

// New builds the Gin engine: middleware chain, health/swagger routes, and
// module handlers.
func (d *dependencies) New() *gin.Engine {
	r := gin.New()

	middlewareChain := []gin.HandlerFunc{
		gin.CustomRecovery(func(c *gin.Context, err any) {
			path := c.FullPath()
			if path == "" {
				path = "<unmatched>"
			}
			fields := []zap.Field{
				zap.String("panic", fmt.Sprintf("%v", err)),
				zap.String("stack", string(debug.Stack())),
				zap.String("method", c.Request.Method),
				zap.String("path", path),
			}
			if requestID := middleware.GetRequestID(c.Request.Context()); requestID != "" {
				fields = append(fields, zap.String("request_id", requestID))
			}
			d.logger.Error("panic recovered", fields...)
			c.AbortWithStatus(http.StatusInternalServerError)
		}),
		middleware.RequestID,
	}
	if d.requestBodyLimit != nil {
		middlewareChain = append(middlewareChain, d.requestBodyLimit)
	}
	if d.requestLog != nil {
		middlewareChain = append(middlewareChain, d.requestLog)
	}
	r.Use(middlewareChain...)

	r.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	if d.readiness != nil {
		r.GET("/ready", d.readiness)
	}
	r.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler))
	r.POST("/example", d.example)
	if d.checkoutAuth != nil && d.checkout != nil && d.checkoutStatus != nil {
		r.POST("/v1/cart/checkout", d.checkoutAuth, d.checkout)
		r.GET(checkout.OrderStatusPathPrefix+":order_id", d.checkoutAuth, d.checkoutStatus)
	}
	if d.checkoutAuth != nil && d.flashSale != nil {
		r.POST("/v1/flash-sale/checkout", d.checkoutAuth, d.flashSale)
	}
	if d.paymentWebhook != nil {
		r.POST("/v1/payment/webhook", d.paymentWebhook)
	}

	return r
}
