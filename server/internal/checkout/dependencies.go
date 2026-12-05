package checkout

import (
	"database/sql"

	"groveone/server/internal/inventory"
	"groveone/server/internal/order"
)

type DependenciesConfig struct {
	DB        *sql.DB
	Inventory inventory.Service
	Orders    order.Service
}

type dependencies struct {
	db        *sql.DB
	inventory inventory.Service
	orders    order.Service
}

func NewDependencies(config *DependenciesConfig) *dependencies {
	return &dependencies{db: config.DB, inventory: config.Inventory, orders: config.Orders}
}
