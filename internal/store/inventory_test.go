package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// seededProduct creates a stocked product and returns it.
func seededProduct(t *testing.T, st *Store) *Product {
	t.Helper()
	cat := testCategory(t, st)
	in := testProduct(t, st, cat.ID)
	p, err := st.CreateProduct(context.Background(), in)
	if err != nil {
		t.Fatalf("CreateProduct: %v", err)
	}
	return p
}

func ptrInt(v int) *int { return &v }

func TestApplyStockChangeRecordsMovement(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)
	p := seededProduct(t, st)

	mv, after, err := st.ApplyStockChange(ctx, p.ID, StockChange{
		Delta: ptrInt(5), Reason: "supplier delivery", Actor: "admin@nexus.dev",
	})
	if err != nil {
		t.Fatalf("ApplyStockChange: %v", err)
	}
	if mv.Delta != 5 || mv.StockBefore != 10 || mv.StockAfter != 15 {
		t.Errorf("movement = %+v, want 10 -> 15 with delta 5", mv)
	}
	if mv.Actor != "admin@nexus.dev" || mv.Reason != "supplier delivery" {
		t.Errorf("movement lost its metadata: %+v", mv)
	}
	if after.Stock != 15 {
		t.Errorf("product stock = %d, want 15", after.Stock)
	}

	// An absolute level replaces the stock rather than adding to it.
	mv, _, err = st.ApplyStockChange(ctx, p.ID, StockChange{
		Absolute: ptrInt(4), Reason: "cycle count", Actor: "admin@nexus.dev",
	})
	if err != nil {
		t.Fatalf("ApplyStockChange absolute: %v", err)
	}
	if mv.StockBefore != 15 || mv.StockAfter != 4 || mv.Delta != -11 {
		t.Errorf("absolute movement = %+v, want 15 -> 4 (delta -11)", mv)
	}

	// The ledger keeps both rows, newest first.
	list, err := st.ListStockMovements(ctx, p.ID, 10)
	if err != nil {
		t.Fatalf("ListStockMovements: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("ledger has %d rows, want 2", len(list))
	}
	if list[0].Reason != "cycle count" {
		t.Errorf("newest ledger row is %q, want the cycle count", list[0].Reason)
	}
	if list[0].SKU == "" || list[0].ProductName == "" {
		t.Errorf("the ledger join lost the product identity: %+v", list[0])
	}
}

func TestApplyStockChangeRejections(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)
	p := seededProduct(t, st)

	cases := []struct {
		name   string
		change StockChange
		sent   error
	}{
		{"below zero", StockChange{Delta: ptrInt(-50), Reason: "overshoot"}, ErrNegativeStock},
		{"absolute below zero", StockChange{Absolute: ptrInt(-1), Reason: "typo"}, ErrNegativeStock},
		{"no reason", StockChange{Delta: ptrInt(1)}, nil},
		{"zero delta", StockChange{Delta: ptrInt(0), Reason: "nothing"}, nil},
		{"no-op", StockChange{Absolute: ptrInt(10), Reason: "same level"}, nil},
		{"both modes", StockChange{Delta: ptrInt(1), Absolute: ptrInt(2), Reason: "ambiguous"}, nil},
		{"neither mode", StockChange{Reason: "nothing"}, nil},
		{"reason too long", StockChange{Delta: ptrInt(1), Reason: string(make([]byte, 400))}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := st.ApplyStockChange(ctx, p.ID, tc.change)
			if err == nil {
				t.Fatalf("the change was accepted, want an error (%v)", tc.sent)
			}
			if tc.sent != nil && !errors.Is(err, tc.sent) {
				t.Errorf("error = %v, want a wrapped %v", err, tc.sent)
			}
		})
	}

	// Nothing was written by any of the rejected attempts.
	current, err := st.GetProduct(ctx, p.ID)
	if err != nil {
		t.Fatalf("GetProduct: %v", err)
	}
	if current.Stock != 10 {
		t.Errorf("stock = %d after the rejected changes, want 10", current.Stock)
	}
	list, err := st.ListStockMovements(ctx, p.ID, 10)
	if err != nil {
		t.Fatalf("ListStockMovements: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("the ledger holds %d rows, want none", len(list))
	}

	// An unknown product is a not-found, not a silent success.
	_, _, err = st.ApplyStockChange(ctx, 999999, StockChange{Delta: ptrInt(1), Reason: "ghost"})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("error = %v, want ErrNotFound", err)
	}
}

func TestCancelledOrderReturnsStock(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)

	seeded, err := st.SeedIfEmpty(ctx)
	if err != nil {
		t.Fatalf("SeedIfEmpty: %v", err)
	}
	if !seeded {
		t.Fatal("the demo dataset was not loaded")
	}

	page, err := st.ListOrders(ctx, OrderQuery{PageSize: 50})
	if err != nil {
		t.Fatalf("ListOrders: %v", err)
	}
	var target *Order
	for i := range page.Orders {
		if page.Orders[i].Status == OrderStatusPaid {
			target = &page.Orders[i]
			break
		}
	}
	if target == nil {
		t.Skip("the demo dataset has no paid order to cancel")
	}

	full, err := st.GetOrder(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetOrder: %v", err)
	}
	items := full.Items
	if len(items) == 0 {
		t.Skip("the order has no lines")
	}

	before, err := st.GetProduct(ctx, *items[0].ProductID)
	if err != nil {
		t.Fatalf("GetProduct: %v", err)
	}

	if err := st.CancelOrder(ctx, target.ID); err != nil {
		t.Fatalf("CancelOrder: %v", err)
	}

	after, err := st.GetProduct(ctx, *items[0].ProductID)
	if err != nil {
		t.Fatalf("GetProduct: %v", err)
	}
	if after.Stock != before.Stock+items[0].Quantity {
		t.Errorf("cancelling left stock at %d, want %d", after.Stock, before.Stock+items[0].Quantity)
	}

	// The restock is in the ledger and tied to the order.
	movements, err := st.ListStockMovements(ctx, *items[0].ProductID, 5)
	if err != nil {
		t.Fatalf("ListStockMovements: %v", err)
	}
	if len(movements) == 0 || movements[0].OrderID == nil || *movements[0].OrderID != target.ID {
		t.Errorf("the cancellation is not recorded against the order: %+v", movements)
	}

	// Cancelling twice must not restock twice.
	if err := st.CancelOrder(ctx, target.ID); err == nil {
		t.Error("a second cancellation succeeded, want ErrNotCancellable")
	}
	again, err := st.GetProduct(ctx, *items[0].ProductID)
	if err != nil {
		t.Fatalf("GetProduct: %v", err)
	}
	if again.Stock != after.Stock {
		t.Errorf("the second cancellation restocked again: %d -> %d", after.Stock, again.Stock)
	}
}

func TestSeedRecordsBrowsingHistory(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)
	if _, err := st.SeedIfEmpty(ctx); err != nil {
		t.Fatalf("SeedIfEmpty: %v", err)
	}
	views, err := st.ViewsSince(ctx, WindowStart("30d", time.Now().UTC()))
	if err != nil {
		t.Fatalf("ViewsSince: %v", err)
	}
	total := 0
	for _, d := range views {
		total += d.Orders
	}
	if total < 100 {
		t.Errorf("the demo dataset carries %d product views in the last 30 days, want at least 100", total)
	}
	count, err := st.CountProductViewsSince(ctx, WindowStart("120d", time.Now().UTC()))
	if err != nil {
		t.Fatalf("CountProductViewsSince: %v", err)
	}
	if count < total {
		t.Errorf("120d view count %d is smaller than the 30d count %d", count, total)
	}
}
