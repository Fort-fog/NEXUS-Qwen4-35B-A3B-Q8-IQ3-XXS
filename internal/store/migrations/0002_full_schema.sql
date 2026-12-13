-- 0002: the full NEXUS persistent schema.
-- Introduces the catalog (categories, products), identity (customers,
-- admins), server-side sessions, commerce (orders, order_items), site
-- settings (extended), audit log and product-view analytics.
-- Every table uses CHECK constraints for domain invariants and the
-- indexes below back the catalog filters, order history and dashboard
-- queries.

CREATE TABLE IF NOT EXISTS categories (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    slug        TEXT NOT NULL UNIQUE,
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    tagline     TEXT NOT NULL DEFAULT '',
    sort_order  INTEGER NOT NULL DEFAULT 0,
    image_spec  TEXT NOT NULL DEFAULT '{}',
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL,
    CHECK (slug <> ''),
    CHECK (name <> '')
);

CREATE TABLE IF NOT EXISTS products (
    id                      INTEGER PRIMARY KEY AUTOINCREMENT,
    slug                    TEXT NOT NULL UNIQUE,
    sku                     TEXT NOT NULL UNIQUE,
    name                    TEXT NOT NULL,
    brand                   TEXT NOT NULL,
    category_id             INTEGER NOT NULL REFERENCES categories(id) ON DELETE RESTRICT,
    summary                 TEXT NOT NULL DEFAULT '',
    description_md          TEXT NOT NULL DEFAULT '',
    price_cents             INTEGER NOT NULL CHECK (price_cents >= 0),
    compare_at_price_cents  INTEGER CHECK (compare_at_price_cents IS NULL OR compare_at_price_cents >= price_cents),
    currency                TEXT NOT NULL DEFAULT 'USD',
    stock                   INTEGER NOT NULL DEFAULT 0 CHECK (stock >= 0),
    low_stock_threshold     INTEGER NOT NULL DEFAULT 5 CHECK (low_stock_threshold >= 0),
    rating                  REAL NOT NULL DEFAULT 0 CHECK (rating >= 0 AND rating <= 5),
    review_count            INTEGER NOT NULL DEFAULT 0 CHECK (review_count >= 0),
    is_featured             INTEGER NOT NULL DEFAULT 0 CHECK (is_featured IN (0, 1)),
    is_published            INTEGER NOT NULL DEFAULT 0 CHECK (is_published IN (0, 1)),
    image_spec              TEXT NOT NULL DEFAULT '{}',
    specs_json              TEXT NOT NULL DEFAULT '{}',
    created_at              TEXT NOT NULL,
    updated_at              TEXT NOT NULL,
    deleted_at              TEXT,
    CHECK (slug <> ''),
    CHECK (sku <> ''),
    CHECK (name <> '')
);

CREATE INDEX IF NOT EXISTS idx_products_category   ON products(category_id);
CREATE INDEX IF NOT EXISTS idx_products_brand      ON products(brand);
CREATE INDEX IF NOT EXISTS idx_products_published  ON products(is_published, deleted_at);
CREATE INDEX IF NOT EXISTS idx_products_featured   ON products(is_featured) WHERE is_featured = 1;
CREATE INDEX IF NOT EXISTS idx_products_price      ON products(price_cents);
CREATE INDEX IF NOT EXISTS idx_products_lowstock   ON products(stock, low_stock_threshold) WHERE deleted_at IS NULL;

CREATE TABLE IF NOT EXISTS customers (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    email         TEXT NOT NULL UNIQUE,
    name          TEXT NOT NULL DEFAULT '',
    password_hash TEXT NOT NULL DEFAULT '',
    phone         TEXT NOT NULL DEFAULT '',
    address_json  TEXT NOT NULL DEFAULT '{}',
    created_at    TEXT NOT NULL,
    last_login_at TEXT,
    CHECK (email <> '')
);

CREATE TABLE IF NOT EXISTS admins (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    email           TEXT NOT NULL UNIQUE,
    name            TEXT NOT NULL DEFAULT '',
    password_hash   TEXT NOT NULL DEFAULT '',
    role            TEXT NOT NULL DEFAULT 'admin' CHECK (role IN ('admin', 'superadmin')),
    failed_attempts INTEGER NOT NULL DEFAULT 0 CHECK (failed_attempts >= 0),
    locked_until    TEXT,
    created_at      TEXT NOT NULL,
    last_login_at   TEXT,
    CHECK (email <> '')
);

CREATE TABLE IF NOT EXISTS sessions (
    id          TEXT PRIMARY KEY,
    kind        TEXT NOT NULL CHECK (kind IN ('admin', 'customer', 'cart')),
    admin_id    INTEGER REFERENCES admins(id) ON DELETE CASCADE,
    customer_id INTEGER REFERENCES customers(id) ON DELETE CASCADE,
    csrf_token  TEXT NOT NULL DEFAULT '',
    expires_at  TEXT NOT NULL,
    created_at  TEXT NOT NULL,
    ip          TEXT NOT NULL DEFAULT '',
    user_agent  TEXT NOT NULL DEFAULT '',
    CHECK (
        (kind = 'admin'    AND admin_id IS NOT NULL AND customer_id IS NULL) OR
        (kind = 'customer' AND customer_id IS NOT NULL AND admin_id IS NULL) OR
        (kind = 'cart')
    )
);

CREATE INDEX IF NOT EXISTS idx_sessions_expires ON sessions(expires_at);
CREATE INDEX IF NOT EXISTS idx_sessions_admin    ON sessions(admin_id) WHERE admin_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS orders (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    number           TEXT UNIQUE,
    customer_id      INTEGER REFERENCES customers(id) ON DELETE SET NULL,
    email            TEXT NOT NULL,
    status           TEXT NOT NULL DEFAULT 'pending' CHECK (status IN
        ('pending', 'paid', 'packed', 'shipped', 'delivered', 'cancelled', 'refunded')),
    subtotal_cents   INTEGER NOT NULL DEFAULT 0 CHECK (subtotal_cents >= 0),
    shipping_cents   INTEGER NOT NULL DEFAULT 0 CHECK (shipping_cents >= 0),
    tax_cents        INTEGER NOT NULL DEFAULT 0 CHECK (tax_cents >= 0),
    total_cents      INTEGER NOT NULL DEFAULT 0 CHECK (total_cents >= 0),
    currency         TEXT NOT NULL DEFAULT 'USD',
    payment_ref      TEXT NOT NULL DEFAULT '',
    shipping_json    TEXT NOT NULL DEFAULT '{}',
    notes            TEXT NOT NULL DEFAULT '',
    created_at       TEXT NOT NULL,
    updated_at       TEXT NOT NULL,
    placed_at        TEXT,
    CHECK (email <> ''),
    CHECK (number IS NULL OR number <> '')
);

CREATE INDEX IF NOT EXISTS idx_orders_status  ON orders(status);
CREATE INDEX IF NOT EXISTS idx_orders_created ON orders(created_at);
CREATE INDEX IF NOT EXISTS idx_orders_email   ON orders(email);

CREATE TABLE IF NOT EXISTS order_items (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    order_id         INTEGER NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
    product_id       INTEGER REFERENCES products(id) ON DELETE SET NULL,
    product_name     TEXT NOT NULL,
    sku              TEXT NOT NULL DEFAULT '',
    unit_price_cents INTEGER NOT NULL CHECK (unit_price_cents >= 0),
    quantity         INTEGER NOT NULL CHECK (quantity > 0),
    line_total_cents INTEGER NOT NULL CHECK (line_total_cents >= 0)
);

CREATE INDEX IF NOT EXISTS idx_order_items_order   ON order_items(order_id);
CREATE INDEX IF NOT EXISTS idx_order_items_product ON order_items(product_id);

-- Settings gains a value type and modification timestamp (base table from 0001).
ALTER TABLE settings ADD COLUMN type TEXT NOT NULL DEFAULT 'string';
ALTER TABLE settings ADD COLUMN updated_at TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS audit_log (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    actor       TEXT NOT NULL DEFAULT '',
    action      TEXT NOT NULL,
    entity      TEXT NOT NULL DEFAULT '',
    entity_id   TEXT NOT NULL DEFAULT '',
    detail_json TEXT NOT NULL DEFAULT '{}',
    created_at  TEXT NOT NULL,
    CHECK (action <> '')
);

CREATE INDEX IF NOT EXISTS idx_audit_created ON audit_log(created_at);
CREATE INDEX IF NOT EXISTS idx_audit_entity  ON audit_log(entity, entity_id);

CREATE TABLE IF NOT EXISTS product_views (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    product_id INTEGER NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_product_views_product ON product_views(product_id);
CREATE INDEX IF NOT EXISTS idx_product_views_created ON product_views(created_at);
