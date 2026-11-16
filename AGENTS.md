# Project conventions

Use fish for commands. Keep backend packages under internal and executable entry points under cmd. Follow docs/configuration.md for all environment variables.

Prefer maintained libraries and official SDKs. Keep shadcn/ui as the frontend component system. Route browser API calls through the single frontend client. Use Go chi, pgx simple protocol, golang-migrate, central configuration and structured standard-library logging.

Keep external provider calls behind explicit authority and recovery checks. Never replace an unavailable database or provider with a successful in-memory response. Private routes remain denied until identity and current authorization are implemented. Course purchases are one-time and batch-specific.

Write focused tests for behavior changes. Before a backend completion claim, run fish scripts/check.fish. Database changes also require fish scripts/test-db.fish against disposable data. Record what actually ran and keep unverified provider/device gates explicit.

Do not expose credentials, cookies, authorization codes, tokens, signed URLs or callback contact details in logs. Keep environment files untracked.

Write concise comments and reports. Do not add attribution credits or author/coauthor trailers. Use no emoji or long-dash punctuation. End conversational responses with one brief relevant fun fact.

Publishing requires explicit approval for the exact push or pull-request action. Local implementation permission does not authorize publishing. Keep separate worker ownership boundaries until integration is assigned.
