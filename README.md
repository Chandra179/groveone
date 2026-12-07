## Documentation

- [Order and inventory system](./docs/order-inventory-system.md)
- [Neon PostgreSQL setup and cutover](./docs/neon-postgres.md)
- [Historical capacity evidence](./docs/capacity-evidence.md)

## Directory structure

```text
groveone/
├── .agents/                  # Repository-specific agent guidance
├── .github/workflows/        # CI workflows
├── docs/                     # Project documentation
├── scripts/                  # Development and maintenance scripts
├── server/
│   ├── cmd/groveone/         # Go API server entry point
│   ├── config/               # Server configuration
│   ├── internal/             # Internal feature modules and constants
│   ├── logger/               # Logging setup
│   ├── middleware/           # HTTP middleware
│   ├── mocks/                # Generated and test mocks
│   ├── router/               # HTTP route registration
│   └── store/                # Persistence and database migrations
├── web/
│   └── src/
│       ├── api/              # API client and request types
│       ├── components/       # Shared UI components
│       ├── lib/              # Frontend utilities
│       └── pages/            # Application pages
├── Containerfile             # Container image definition
├── Makefile                  # Common development commands
├── go.mod                    # Go module and dependencies
└── TODO.md                   # Project task list
```
