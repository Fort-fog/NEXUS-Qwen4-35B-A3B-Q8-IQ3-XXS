# Release snapshot — step-015

Date: 2026-12-13. The owner accepted the working local site. This is an as-is application source release, not a repair or rewrite.

## Source provenance

- Original source commit: `4fa5b9a41c1b67ee564a8e6b1dd2a16de18f7c16`.
- Original git-archive SHA256: `ddf69140b727c34aa8dff78c70beee1c374c55a1e41699a44b10d0e65612e154`.
- Application code, original test scripts, license, go.mod/go.sum and Makefile are preserved byte-for-byte.
- Original README preserved as `README.original.md`. New presentation README, model report, this release note, and selected storefront screenshots added. `.gitignore` extended to exclude generated work artifacts while preserving the four original helper scripts.
- Excluded: Chrome profile/cache/history, cookie jar, runtime HTML captures/logs, other generated test outputs and all original Git history. No live SQLite database, credentials from a live database, or model weights included. Seeded public demo credentials in original source and documentation remain unchanged.
- Historical `work/` helper scripts may contain machine-specific paths and are not a portable test entrypoint. Use `scripts/` for normal tests.

## Independent static review

114 Go files, 38,475 Go lines including tests, 284 internal test functions, 24 HTML templates, 5 migrations, 5 CSS and 16 JS files. The archive was inspected statically; Go formatting and Bash/JavaScript syntax checks passed. Independent full Go tests were not rerun because the available audit toolchain was older than the required version.

## Known limitations (intentionally unchanged)

- Checkout creates the order before coupon redemption and cart clearing; failure after order commit can leave partial business state. End-to-end atomicity/idempotency is not independently proven.
- Payments are simulated. Seed credentials and default cookie/HTTP settings are for local use. Restrict the listener to loopback and do not expose the demo to the internet. Production use requires separate security and payment work.
- Synchronous `slog` writes can block HTTP completion when stderr is attached to a stalled terminal. During manual acceptance, this was observed with a transient systemd PTY service; switching to journal output and relaunching restored responsiveness according to the operator. Keep the service output drained, use separate live journal viewing, and configure bounded log storage. Do not treat this as a code-level fix.
- `/readyz` does not check database availability. Visual checks have coverage gaps and may use programmatic form submission; 38 captures are not proof of complete user interaction coverage.
- For backups of a live WAL-mode SQLite database, use SQLite's supported online backup mechanism or stop the service before copying a consistent database. The original README's simple `cp` guidance is not sufficient for an active WAL database.
- Audit event writes after some mutations are best-effort, not atomic with every mutation.

No application changes were made in preparing this release. Full production acceptance and exhaustive security audit are outside the verified evidence.
