<div align="center">

# NEXUS

**A locally developed AI-built electronics store**

Qwen4-35B-A3B · Q8 development · UD-IQ3_XXS final repair · NIGHTHAND

![Go](https://img.shields.io/badge/Go-1.27.4-00ADD8?logo=go&logoColor=white)
![SQLite](https://img.shields.io/badge/SQLite-pure%20Go-003B57?logo=sqlite)
![License](https://img.shields.io/badge/license-MIT-22c55e)
![Snapshot](https://img.shields.io/badge/source-step--015-7950f2)

[Model settings & run evidence](docs/AI-DEVELOPMENT.md) · [Original documentation](README.original.md) · [Changelog](CHANGELOG.md) · [Audit & limitations](docs/RELEASE-NOTES.md)

![NEXUS storefront, product page and mobile layout](docs/screenshots/overview.png)

</div>

## Built by local AI

NEXUS is a self-contained, server-rendered electronics shop with a full administration console. The original application was developed by **Qwen4-35B-A3B Q8**, using NIGHTHAND (a FreeHand-derived agent harness). **Qwen4-35B-A3B UD-IQ3_XXS** subsequently completed the final admin layout repair, step-015. The two runs are different stages of the same project, not a controlled model benchmark.

| | Original development | Final admin repair |
|---|---|---|
| Model | Qwen4-35B-A3B Q8 | Qwen4-35B-A3B UD-IQ3_XXS |
| Engine | Strata HIP 0.1.74 profile | Strata HIP 0.1.76 observed |
| Context | 131,072 tokens | 131,072 tokens |
| Elapsed time | 9 h 13 m 27 s | 1 h 29 m 05 s |
| Result | 9/9 stages; 26/26 dispatcher checks | step-015 accepted; 71 admin E2E checks; race pass; 38/38 captures |
| Source revision | `bac5a3ea4ccc` | `4fa5b9a41c1b` |

Hardware: AMD Ryzen 7 5700X, Radeon RX 7800 XT (16 GB VRAM), 64 GB RAM, Ubuntu Linux. Original development used native session rotation without model-generated history compaction. The final site was manually accepted by the operator on 2026-12-13. Results above are from recorded operator runs, not a new independent benchmark.

## Features

- Responsive storefront, catalogue, categories, filters, search and generated SVG product art.
- Shopping basket, coupons, shipping, checkout, order history and customer accounts.
- Admin dashboard, product and inventory management, orders, customers, settings, audit events and role-based access.
- SQLite persistence, bcrypt authentication, server-side sessions, CSRF and rate limiting.
- Standard Go HTTP server, embedded HTML/CSS/JavaScript and only two direct Go dependencies. No frontend build step.

## Run locally

Requires the Go toolchain specified in `go.mod` (1.27.4). On a fresh checkout:

```bash
go build -o bin/nexus ./cmd/nexus
./bin/nexus -addr 127.0.0.1:8080 -db data/nexus.db -seed=true
```

Open `http://127.0.0.1:8080/` for the store or `http://127.0.0.1:8080/admin/login` for administration. Seeded demo login information is in the [original documentation](README.original.md#getting-started). Use a fresh demo database, never an existing production database. On later starts use `-seed=false` with your existing database. Do not use `-reset` unless you intend to delete that database.

> **Local demonstration release.** Payments are simulated, seeded credentials are public, and the application has not received an exhaustive production security audit. Do not expose the demo to the public internet. See [release notes](docs/RELEASE-NOTES.md) for known limitations, including safe SQLite backups and log handling.

## Repository layout

```text
cmd/nexus/   executable entrypoint
internal/    store, auth, catalogue, shop, admin API and embedded web UI
scripts/     original smoke, E2E, performance and browser checks
work/        original historical helper scripts (not required for runtime)
docs/        model/run evidence, release notes, selected demo screenshots
```

## Tests

```bash
make test
make race
make e2e
make admin-e2e
make verify
```

Run tests against disposable demo data. Review the scripts before execution. Browser helpers may require a separately installed Chrome and local configuration.

## Preview

| Desktop | Mobile |
|---|---|
| ![Desktop storefront](docs/screenshots/storefront.png) | <img src="docs/screenshots/mobile.png" width="230" alt="Mobile storefront"> |

Screenshots are taken from the supplied development artifacts; they are not a fresh browser benchmark of this publication package.

## Provenance & license

Application source snapshot: `4fa5b9a41c1b67ee564a8e6b1dd2a16de18f7c16` (step-015). The application code and original test scripts are byte-for-byte unchanged. This publication adds documentation, selected screenshots and ignore rules; it excludes generated browser profiles, logs, cookie jars, captured HTML and other runtime artifacts. The original source README and changelog are retained. No original Git history is imported.

MIT — see [LICENSE](LICENSE).

---

**RU:** Основной NEXUS написан локальной Qwen4-35B-A3B Q8. Квантизация UD-IQ3_XXS использовалась для финального ремонта админки step-015. Исходники приложения опубликованы без исправлений; результаты прогонов, параметры моделей и ограничения приведены отдельно. Это демонстрационный интернет-магазин, а не сертифицированный коммерческий продукт.
