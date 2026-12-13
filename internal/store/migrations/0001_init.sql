-- 0001: initial schema scaffold.
-- Product, category, order and customer tables are introduced by the
-- seed/catalog task; the settings key-value store backs website settings.

CREATE TABLE settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL DEFAULT ''
);
