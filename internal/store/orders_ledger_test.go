package store

import (
	"context"
	"strings"
	"testing"
)

// ledgerProduct creates a published product with a known stock level.
func ledgerProduct(t *testing.T, st *Store, catID int64, slug string, stock int) *Product {
	t.Helper()
	in := testProduct(t, st, catID)
	in.Slug = slug
	in.SKU = strings.ToUpper(slug)
	in.Name = slug
	in.Stock = stock
	p, err := st.CreateProduct(context.Background(), in)
	if err != nil {
		t.Fatalf("CreateProduct %s: %v", slug, err)
	}
	return p
}

// TestCheckoutRecordsOneMovementPerLine is the regression test for the defect
// where a checkout decremented products.stock without writing to the inventory
// ledger: the admin inventory screen could explain a cancellation but never
// the sale, so the ledger and products.stock told different stories.
func TestCheckoutRecordsOneMovementPerLine(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)
	cat := testCategory(t, st)
	first := ledgerProduct(t, st, cat.ID, "ledger-first", 10)
	second := ledgerProduct(t, st, cat.ID, "ledger-second", 4)

	order, err := st.CreateOrder(ctx, NewOrder{
		Email: "ledger@example.com", Currency: "USD", Status: OrderStatusPaid,
		Items: []NewOrderItem{
			{ProductID: first.ID, Quantity: 3},
			{ProductID: second.ID, Quantity: 1},
		},
	}, 900, 0)
	if err != nil {
		t.Fatalf("CreateOrder: %v", err)
	}

	for _, line := range []struct {
		product *Product
		qty     int
	}{
		{first, 3}, {second, 1},
	} {
		after, err := st.GetProduct(ctx, line.product.ID)
		if err != nil {
			t.Fatalf("GetProduct: %v", err)
		}
		if want := line.product.Stock - line.qty; after.Stock != want {
			t.Errorf("%s stock = %d, want %d", line.product.Slug, after.Stock, want)
		}

		movements, err := st.ListStockMovements(ctx, line.product.ID, 10)
		if err != nil {
			t.Fatalf("ListStockMovements: %v", err)
		}
		if len(movements) != 1 {
			t.Fatalf("%s has %d ledger rows, want exactly 1 from the checkout", line.product.Slug, len(movements))
		}
		mv := movements[0]
		if mv.Delta != -line.qty {
			t.Errorf("%s delta = %d, want %d", line.product.Slug, mv.Delta, -line.qty)
		}
		if mv.StockBefore != line.product.Stock || mv.StockAfter != after.Stock {
			t.Errorf("%s movement %d -> %d, want %d -> %d", line.product.Slug,
				mv.StockBefore, mv.StockAfter, line.product.Stock, after.Stock)
		}
		if mv.OrderID == nil || *mv.OrderID != order.ID {
			t.Errorf("%s movement is not tied to the order: %+v", line.product.Slug, mv)
		}
		if mv.Actor != SystemActor {
			t.Errorf("%s movement actor = %q, want %q", line.product.Slug, mv.Actor, SystemActor)
		}
		if !strings.Contains(mv.Reason, order.Number) {
			t.Errorf("%s movement reason %q does not name order %s", line.product.Slug, mv.Reason, order.Number)
		}
		// The ledger has to be able to explain the current stock level: the
		// newest movement ends exactly where products.stock is.
		if mv.StockAfter != after.Stock {
			t.Errorf("%s ledger ends at %d but the product holds %d",
				line.product.Slug, mv.StockAfter, after.Stock)
		}
	}
}

// TestCheckoutAndCancelKeepTheLedgerConsistent walks a full cycle: the sale
// reserves units, the cancellation returns them, and after both steps the
// newest ledger row for every product equals the stock the catalog reports.
func TestCheckoutAndCancelKeepTheLedgerConsistent(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)
	cat := testCategory(t, st)
	product := ledgerProduct(t, st, cat.ID, "ledger-cycle", 8)

	order, err := st.CreateOrder(ctx, NewOrder{
		Email: "cycle@example.com", Currency: "USD", Status: OrderStatusPending,
		Items: []NewOrderItem{{ProductID: product.ID, Quantity: 5}},
	}, 0, 0)
	if err != nil {
		t.Fatalf("CreateOrder: %v", err)
	}
	if err := st.CancelOrder(ctx, order.ID); err != nil {
		t.Fatalf("CancelOrder: %v", err)
	}

	after, err := st.GetProduct(ctx, product.ID)
	if err != nil {
		t.Fatalf("GetProduct: %v", err)
	}
	if after.Stock != 8 {
		t.Errorf("stock after place and cancel = %d, want the original 8", after.Stock)
	}

	movements, err := st.ListStockMovements(ctx, product.ID, 10)
	if err != nil {
		t.Fatalf("ListStockMovements: %v", err)
	}
	if len(movements) != 2 {
		t.Fatalf("ledger has %d rows, want the sale and the cancellation", len(movements))
	}
	// Newest first: the cancellation (+5) then the sale (-5).
	if movements[0].Delta != 5 || movements[1].Delta != -5 {
		t.Errorf("ledger deltas = %d, %d; want +5 then -5", movements[0].Delta, movements[1].Delta)
	}
	if movements[0].StockAfter != after.Stock || movements[0].StockBefore != movements[1].StockAfter {
		t.Errorf("ledger is not continuous: %+v then %+v against stock %d",
			movements[1], movements[0], after.Stock)
	}
	for _, mv := range movements {
		if mv.OrderID == nil || *mv.OrderID != order.ID {
			t.Errorf("movement %+v is not tied to order %d", mv, order.ID)
		}
	}
}

// TestCheckoutMovementIsRolledBackWithTheOrder proves the ledger never keeps a
// row for an order that was not created: an oversell must leave no trace.
func TestCheckoutMovementIsRolledBackWithTheOrder(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)
	cat := testCategory(t, st)
	product := ledgerProduct(t, st, cat.ID, "ledger-rollback", 2)

	// Two units are available; asking for three must fail wholly.
	if _, err := st.CreateOrder(ctx, NewOrder{
		Email: "rollback@example.com", Currency: "USD",
		Items: []NewOrderItem{{ProductID: product.ID, Quantity: 3}},
	}, 0, 0); err == nil {
		t.Fatal("an order for more units than stock succeeded")
	}
	movements, err := st.ListStockMovements(ctx, product.ID, 10)
	if err != nil {
		t.Fatalf("ListStockMovements: %v", err)
	}
	if len(movements) != 0 {
		t.Errorf("the rejected order left %d ledger rows behind", len(movements))
	}
	after, err := st.GetProduct(ctx, product.ID)
	if err != nil {
		t.Fatalf("GetProduct: %v", err)
	}
	if after.Stock != 2 {
		t.Errorf("stock = %d after the rejected order, want 2", after.Stock)
	}
}

// TestSplitLinesForOneProductChainCorrectly covers the order that lists the
// same product twice: each line reserves units in turn, so the ledger has to
// chain before -> after -> before across the two rows and still end where
// products.stock is.
func TestSplitLinesForOneProductChainCorrectly(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)
	cat := testCategory(t, st)
	product := ledgerProduct(t, st, cat.ID, "ledger-split", 9)

	order, err := st.CreateOrder(ctx, NewOrder{
		Email: "split@example.com", Currency: "USD", Status: OrderStatusPaid,
		Items: []NewOrderItem{
			{ProductID: product.ID, Quantity: 4},
			{ProductID: product.ID, Quantity: 3},
		},
	}, 0, 0)
	if err != nil {
		t.Fatalf("CreateOrder: %v", err)
	}

	movements, err := st.ListStockMovements(ctx, product.ID, 10)
	if err != nil {
		t.Fatalf("ListStockMovements: %v", err)
	}
	if len(movements) != 2 {
		t.Fatalf("ledger has %d rows, want one per line", len(movements))
	}
	// Newest first: 3 units then 4.
	first, second := movements[0], movements[1]
	if first.Delta != -3 || second.Delta != -4 {
		t.Errorf("deltas = %d, %d; want -3 then -4", first.Delta, second.Delta)
	}
	if second.StockBefore != 9 || second.StockAfter != 5 {
		t.Errorf("first line recorded %d -> %d, want 9 -> 5", second.StockBefore, second.StockAfter)
	}
	if first.StockBefore != second.StockAfter || first.StockAfter != 2 {
		t.Errorf("second line recorded %d -> %d, want 5 -> 2", first.StockBefore, first.StockAfter)
	}
	after, err := st.GetProduct(ctx, product.ID)
	if err != nil {
		t.Fatalf("GetProduct: %v", err)
	}
	if after.Stock != 2 || first.StockAfter != after.Stock {
		t.Errorf("product holds %d and the ledger ends at %d, want both 2", after.Stock, first.StockAfter)
	}
	for _, mv := range movements {
		if mv.OrderID == nil || *mv.OrderID != order.ID {
			t.Errorf("movement %+v is not tied to order %d", mv, order.ID)
		}
	}
}
