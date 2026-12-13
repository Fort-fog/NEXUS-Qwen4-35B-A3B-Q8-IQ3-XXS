-- 0005: newsletter subscriptions.
-- The storefront footer collects addresses for the product newsletter. The
-- table is deliberately tiny: one row per normalised (lower-cased, trimmed)
-- address, so the same person can never be stored twice and the admin panel
-- can export the list.

CREATE TABLE IF NOT EXISTS newsletter_subscribers (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    email      TEXT    NOT NULL,
    source     TEXT    NOT NULL DEFAULT 'footer',
    created_at TEXT    NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_newsletter_email ON newsletter_subscribers(email);
CREATE INDEX IF NOT EXISTS idx_newsletter_created ON newsletter_subscribers(created_at);
