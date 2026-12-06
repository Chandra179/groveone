package order

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"groveone/server/internal/inventory"
)

type DependenciesConfig struct {
	DB            *sql.DB
	Inventory     inventory.Service
	Payment       PaymentProvider
	WebhookSecret string
	PaymentWindow time.Duration
}

type dependencies struct {
	db            *sql.DB
	inventory     inventory.Service
	payment       PaymentProvider
	webhookSecret string
	paymentWindow time.Duration
}

func NewDependencies(config *DependenciesConfig) *dependencies {
	window := config.PaymentWindow
	if window <= 0 {
		window = defaultPaymentWindow
	}
	payment := config.Payment
	if payment == nil {
		payment = defaultPaymentProvider{}
	}
	return &dependencies{
		db:            config.DB,
		inventory:     config.Inventory,
		payment:       payment,
		webhookSecret: config.WebhookSecret,
		paymentWindow: window,
	}
}

type defaultPaymentProvider struct{}

func (defaultPaymentProvider) CreateSession(_ context.Context, orderID string, _ []inventory.Item, _ time.Time) (PaymentSession, error) {
	return PaymentSession{
		SessionID:   "sess_" + orderID,
		PaymentLink: fmt.Sprintf("https://pay.example.com/sessions/%s", orderID),
	}, nil
}

func (defaultPaymentProvider) GetSessionStatus(_ context.Context, _ string, _ string) (PaymentStatus, error) {
	return PaymentStatus{Outcome: OutcomePending}, nil
}

func (defaultPaymentProvider) RefundPayment(_ context.Context, _ string, _ string) error {
	return nil
}
