package router

import (
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

type dependencies struct {
	logger           *zap.Logger
	requestLog       gin.HandlerFunc
	requestBodyLimit gin.HandlerFunc
	readiness        gin.HandlerFunc
	example          gin.HandlerFunc
	checkoutAuth     gin.HandlerFunc
	checkout         gin.HandlerFunc
	flashSale        gin.HandlerFunc
	checkoutStatus   gin.HandlerFunc
	paymentWebhook   gin.HandlerFunc
}

type DependenciesConfig struct {
	Logger           *zap.Logger
	RequestLog       gin.HandlerFunc
	RequestBodyLimit gin.HandlerFunc
	Readiness        gin.HandlerFunc
	Example          gin.HandlerFunc
	CheckoutAuth     gin.HandlerFunc
	Checkout         gin.HandlerFunc
	FlashSale        gin.HandlerFunc
	CheckoutStatus   gin.HandlerFunc
	PaymentWebhook   gin.HandlerFunc
}

func NewDependencies(deps *DependenciesConfig) *dependencies {
	return &dependencies{
		logger:           deps.Logger,
		requestLog:       deps.RequestLog,
		requestBodyLimit: deps.RequestBodyLimit,
		readiness:        deps.Readiness,
		example:          deps.Example,
		checkoutAuth:     deps.CheckoutAuth,
		checkout:         deps.Checkout,
		flashSale:        deps.FlashSale,
		checkoutStatus:   deps.CheckoutStatus,
		paymentWebhook:   deps.PaymentWebhook,
	}
}
