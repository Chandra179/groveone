package middleware

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

const shopperIDKey contextKey = "shopperID"

func GetShopperID(ctx context.Context) string {
	id, _ := ctx.Value(shopperIDKey).(string)
	return id
}

// CheckoutGateway accepts shopper identity from the authenticated gateway.
func CheckoutGateway(token string) gin.HandlerFunc {
	expected := sha256.Sum256([]byte("Bearer " + token))
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		auth := c.Request.Header.Values("Authorization")
		shopper := c.Request.Header.Values("X-Shopper-ID")
		if token == "" || len(auth) != 1 || len(shopper) != 1 || strings.TrimSpace(shopper[0]) == "" {
			abortCheckoutAuthentication(c)
			return
		}
		provided := sha256.Sum256([]byte(auth[0]))
		if subtle.ConstantTimeCompare(expected[:], provided[:]) != 1 {
			abortCheckoutAuthentication(c)
			return
		}
		ctx := context.WithValue(c.Request.Context(), shopperIDKey, strings.TrimSpace(shopper[0]))
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

func abortCheckoutAuthentication(c *gin.Context) {
	c.Header("WWW-Authenticate", "Bearer")
	c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "authentication_required"})
}
