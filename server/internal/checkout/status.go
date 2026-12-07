package checkout

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"groveone/server/internal/inventory"
	"groveone/server/internal/order"
)

func (d *dependencies) loadShopperCheckout(ctx context.Context, shopperID, orderID string) (checkoutStatus, error) {
	var route string
	err := d.db.QueryRowContext(ctx, `SELECT inventory_route FROM checkout_requests
		WHERE order_id = $1 AND shopper_id = $2`, orderID, shopperID).Scan(&route)
	if errors.Is(err, sql.ErrNoRows) {
		return checkoutStatus{}, inventory.ErrReservationNotFound
	}
	if err != nil {
		return checkoutStatus{}, fmt.Errorf("load checkout route: %w", err)
	}
	if route != primaryRoute {
		return checkoutStatus{}, fmt.Errorf("checkout inventory route unavailable: %q", route)
	}

	if d.orders != nil {
		ord, ordErr := d.orders.GetOrder(ctx, orderID)
		if ordErr == nil {
			status := checkoutStatus{
				OrderID: ord.OrderID,
				Status:  ord.OrderState,
				Items:   ord.Items,
			}
			if ord.OrderState == order.StatePendingPayment {
				status.PaymentLink = ord.PaymentLink
			}
			return status, nil
		}
		// Fall back to Inventory when the order has not been created yet or Order DB is unavailable.
	}

	reservation, err := d.inventory.GetReservation(ctx, orderID)
	if err != nil {
		return checkoutStatus{}, err
	}
	return checkoutStatus{
		OrderID: reservation.OrderID,
		Status:  reservation.CheckoutState,
		Items:   reservation.Items,
	}, nil
}
