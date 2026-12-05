package checkout

import "groveone/server/internal/inventory"

type checkoutRequest struct {
	Items []inventory.Item `json:"items"`
}

type acceptedCheckout struct {
	OrderID   string `json:"order_id"`
	Status    string `json:"status"`
	StatusURL string `json:"status_url"`
}

type checkoutStatus struct {
	OrderID     string           `json:"order_id"`
	Status      string           `json:"status"`
	Items       []inventory.Item `json:"items"`
	PaymentLink string           `json:"payment_link,omitempty"`
}
