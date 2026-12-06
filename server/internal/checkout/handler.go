package checkout

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"groveone/server/internal/inventory"
	"groveone/server/middleware"
)

const OrderStatusPathPrefix = "/v1/orders/"

func (d *dependencies) HandleStartCheckout(c *gin.Context) {
	keys := c.Request.Header.Values("Idempotency-Key")
	if len(keys) != 1 || strings.TrimSpace(keys[0]) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "idempotency_key_required"})
		return
	}

	var request checkoutRequest
	if err := decodeCheckoutRequest(c.Request.Body, &request); err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request_too_large"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}

	ctx := c.Request.Context()
	reservation, err := d.startOrResumeCheckout(ctx, middleware.GetShopperID(ctx), strings.TrimSpace(keys[0]), request.Items)
	switch {
	case err == nil:
		statusURL := OrderStatusPathPrefix + reservation.OrderID
		c.Header("Location", statusURL)
		c.JSON(http.StatusAccepted, acceptedCheckout{
			OrderID: reservation.OrderID, Status: reservation.CheckoutState, StatusURL: statusURL,
		})
	case errors.Is(err, inventory.ErrInvalidReservation):
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
	case errors.Is(err, inventory.ErrInsufficientStock):
		c.JSON(http.StatusConflict, gin.H{"error": "insufficient_stock"})
	case errors.Is(err, errIdempotencyConflict):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "idempotency_conflict"})
	default:
		_ = c.Error(err)
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "checkout_unavailable"})
	}
}

// HandleStartFlashSaleCheckout starts or resumes a one-SKU flash-sale checkout.
func (d *dependencies) HandleStartFlashSaleCheckout(c *gin.Context) {
	keys := c.Request.Header.Values("Idempotency-Key")
	if len(keys) != 1 || strings.TrimSpace(keys[0]) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "idempotency_key_required"})
		return
	}

	var request checkoutRequest
	if err := decodeCheckoutRequest(c.Request.Body, &request); err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request_too_large"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}

	ctx := c.Request.Context()
	reservation, err := d.startOrResumeFlashSaleCheckout(ctx, middleware.GetShopperID(ctx),
		strings.TrimSpace(keys[0]), request.Items)
	switch {
	case err == nil:
		statusURL := OrderStatusPathPrefix + reservation.OrderID
		c.Header("Location", statusURL)
		c.JSON(http.StatusAccepted, acceptedCheckout{
			OrderID: reservation.OrderID, Status: reservation.CheckoutState, StatusURL: statusURL,
		})
	case errors.Is(err, inventory.ErrInvalidReservation):
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
	case errors.Is(err, errFlashSaleSoldOut):
		c.JSON(http.StatusConflict, gin.H{"error": "sold_out"})
	case errors.Is(err, inventory.ErrInsufficientStock), errors.Is(err, inventory.ErrStockNotFound):
		c.JSON(http.StatusConflict, gin.H{"error": "insufficient_stock"})
	case errors.Is(err, errFlashSaleStatusUnknown):
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "stock_status_unknown"})
	case errors.Is(err, errIdempotencyConflict):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "idempotency_conflict"})
	default:
		_ = c.Error(err)
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "checkout_unavailable"})
	}
}

func (d *dependencies) HandleCheckoutStatus(c *gin.Context) {
	ctx := c.Request.Context()
	status, err := d.loadShopperCheckout(ctx, middleware.GetShopperID(ctx), c.Param("order_id"))
	switch {
	case err == nil:
		c.JSON(http.StatusOK, status)
	case errors.Is(err, inventory.ErrReservationNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "order_not_found"})
	default:
		_ = c.Error(err)
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "checkout_unavailable"})
	}
}

func decodeCheckoutRequest(body io.Reader, request *checkoutRequest) error {
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(request); err != nil {
		return err
	}
	var trailing json.RawMessage
	err := decoder.Decode(&trailing)
	switch {
	case errors.Is(err, io.EOF):
		return nil
	case err == nil:
		return errors.New("checkout body contains more than one JSON value")
	default:
		return err
	}
}
