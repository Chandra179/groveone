package order

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"groveone/server/store"
)

// HandlePaymentWebhook verifies the provider signature and durably queues the payment event.
func (d *dependencies) HandlePaymentWebhook(c *gin.Context) {
	if d.webhookSecret == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "webhook_secret_not_configured"})
		return
	}

	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request_too_large"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}

	sig := strings.TrimSpace(c.GetHeader("X-Payment-Signature"))
	if !verifyWebhookSignature(d.webhookSecret, body, sig) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid_signature"})
		return
	}

	var event PaymentWebhookEvent
	if err := json.Unmarshal(body, &event); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}

	err = d.RecordPaymentEvent(c.Request.Context(), event)
	switch {
	case err == nil:
		c.JSON(http.StatusAccepted, gin.H{"status": "accepted"})
	case errors.Is(err, ErrInvalidPaymentEvent):
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_payment_event"})
	default:
		_ = c.Error(err)
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "webhook_unavailable"})
	}
}

// RecordPaymentEvent durably stores a payment event, deduplicating by event_id.
func (d *dependencies) RecordPaymentEvent(ctx context.Context, event PaymentWebhookEvent) error {
	if strings.TrimSpace(event.EventID) == "" ||
		strings.TrimSpace(event.OrderID) == "" ||
		strings.TrimSpace(event.PaymentVendorTxID) == "" ||
		(event.Outcome != OutcomePaid && event.Outcome != OutcomeFailed) ||
		event.OccurredAt.IsZero() {
		return ErrInvalidPaymentEvent
	}

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	occurredStr := event.OccurredAt.UTC().Format(time.RFC3339Nano)
	return store.RetryPostgresTransaction(ctx, func() error {
		_, err := d.db.ExecContext(ctx, `INSERT INTO payment_events
			(event_id, order_id, payment_vendor_tx_id, outcome, occurred_at, received_at)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (event_id) DO NOTHING`,
			event.EventID, event.OrderID, event.PaymentVendorTxID, event.Outcome, occurredStr, nowStr)
		if err != nil {
			return fmt.Errorf("record payment event: %w", err)
		}
		return nil
	})
}

func verifyWebhookSignature(secret string, payload []byte, signatureHex string) bool {
	if secret == "" || signatureHex == "" {
		return false
	}
	signatureHex = strings.TrimPrefix(signatureHex, "sha256=")
	provided, err := hex.DecodeString(signatureHex)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(payload)
	expected := mac.Sum(nil)
	return hmac.Equal(expected, provided)
}
