-- 0003: the shopping experience.
-- Adds the server-side cart (lines + per-cart checkout state), the coupon
-- table used by the pricing engine and the commerce columns checkout writes
-- onto orders (discount, coupon code and delivery method).

CREATE TABLE IF NOT EXISTS cart_items (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    cart_id    TEXT    NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    product_id INTEGER NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    quantity   INTEGER NOT NULL CHECK (quantity > 0),
    added_at   TEXT    NOT NULL,
    updated_at TEXT    NOT NULL,
    UNIQUE (cart_id, product_id)
);

CREATE INDEX IF NOT EXISTS idx_cart_items_cart    ON cart_items(cart_id);
CREATE INDEX IF NOT EXISTS idx_cart_items_product ON cart_items(product_id);

-- Per-cart checkout state: the applied coupon, the chosen delivery method and
-- the shipping details collected by the checkout form. Keyed by the cart's
-- session id, so it disappears together with the cart.
CREATE TABLE IF NOT EXISTS cart_state (
    cart_id         TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    coupon_code     TEXT NOT NULL DEFAULT '',
    delivery_method TEXT NOT NULL DEFAULT 'standard'
                    CHECK (delivery_method IN ('standard', 'express', 'pickup')),
    email           TEXT NOT NULL DEFAULT '',
    shipping_json   TEXT NOT NULL DEFAULT '{}',
    updated_at      TEXT NOT NULL
);

-- Coupons are real rows, evaluated server side by the pricing engine.
-- "value" is a percentage (1-100) for kind='percent' and an amount in cents
-- for kind='fixed'.
CREATE TABLE IF NOT EXISTS coupons (
    code               TEXT PRIMARY KEY,
    description        TEXT NOT NULL DEFAULT '',
    kind               TEXT NOT NULL CHECK (kind IN ('percent', 'fixed')),
    value              INTEGER NOT NULL CHECK (value > 0),
    min_subtotal_cents INTEGER NOT NULL DEFAULT 0 CHECK (min_subtotal_cents >= 0),
    max_discount_cents INTEGER CHECK (max_discount_cents IS NULL OR max_discount_cents >= 0),
    starts_at          TEXT,
    expires_at         TEXT,
    usage_limit        INTEGER CHECK (usage_limit IS NULL OR usage_limit > 0),
    times_used         INTEGER NOT NULL DEFAULT 0 CHECK (times_used >= 0),
    active             INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    created_at         TEXT NOT NULL,
    updated_at         TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_coupons_active ON coupons(active) WHERE active = 1;

-- Orders gain the fields the checkout writes. Defaults keep historical rows
-- (and the seeded demo orders) valid.
ALTER TABLE orders ADD COLUMN discount_cents INTEGER NOT NULL DEFAULT 0;
ALTER TABLE orders ADD COLUMN coupon_code TEXT NOT NULL DEFAULT '';
ALTER TABLE orders ADD COLUMN delivery_method TEXT NOT NULL DEFAULT 'standard';
