-- 0004: administration operations.
-- Adds the inventory movement ledger (every stock change an administrator
-- makes is recorded with its delta, the resulting stock, the reason and the
-- actor), the customer lock columns used by the admin panel, and the indexes
-- that back the dashboard windows.

CREATE TABLE IF NOT EXISTS inventory_movements (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    product_id   INTEGER NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    delta        INTEGER NOT NULL CHECK (delta <> 0),
    stock_before INTEGER NOT NULL CHECK (stock_before >= 0),
    stock_after  INTEGER NOT NULL CHECK (stock_after >= 0),
    reason       TEXT    NOT NULL CHECK (reason <> ''),
    actor        TEXT    NOT NULL DEFAULT '',
    order_id     INTEGER REFERENCES orders(id) ON DELETE SET NULL,
    created_at   TEXT    NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_inventory_product ON inventory_movements(product_id);
CREATE INDEX IF NOT EXISTS idx_inventory_created ON inventory_movements(created_at);
CREATE INDEX IF NOT EXISTS idx_inventory_actor   ON inventory_movements(actor);

-- A locked customer cannot sign in and the admin panel shows the lock state.
ALTER TABLE customers ADD COLUMN locked INTEGER NOT NULL DEFAULT 0 CHECK (locked IN (0, 1));
ALTER TABLE customers ADD COLUMN locked_at TEXT;
ALTER TABLE customers ADD COLUMN locked_reason TEXT NOT NULL DEFAULT '';
