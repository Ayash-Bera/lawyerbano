# LawyerBano

Local development foundation for the LawyerBano course platform.

The Go API serves published courses and currently available batches from Postgres, and stores validated callback requests. Identity, checkout, live classes, recordings and private learning routes are not connected yet. Their routes return an unavailable error. The recovery barrier starts held.

Read [configuration](docs/configuration.md) for setup, environment variables and checks. Read [public API](docs/public-api.md) for frontend integration. The reviewed launch plan remains the registered session artifact, not a second repository document.

Run commands with fish. Go selects the project toolchain from go.mod. Node and frontend scripts are defined in web/package.json after the frontend slice is integrated.

No production provider setup or deployment is included in this foundation.
