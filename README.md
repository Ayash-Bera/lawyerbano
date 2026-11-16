# LawyerBano

Local development foundation for the LawyerBano course platform.

The Go API serves published courses and available batches from Postgres and stores validated callback requests. Managed identity, durable sessions, profile completion and scoped staff account operations have local implementations. They remain unavailable without complete Auth0 and independent journal configuration and explicit operator release approval. Checkout, live classes, recordings and learning workflows remain unavailable. The financial/media recovery barrier stays held.

Read [configuration](docs/configuration.md) for setup, environment variables and checks. Read [public API](docs/public-api.md) for frontend integration. The reviewed launch plan remains the registered session artifact, not a second repository document.

Run commands with fish. Go selects the project toolchain from go.mod. Node and frontend scripts are defined in web/package.json after the frontend slice is integrated.

No production provider setup or deployment is included. See the identity limits and external proof gates in the configuration guide before enabling account access.
