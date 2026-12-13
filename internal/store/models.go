package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrNotFound is returned by repository getters when no row matches.
var ErrNotFound = errors.New("store: not found")

// ErrConflict is returned when a write violates a uniqueness or
// foreign-key constraint.
var ErrConflict = errors.New("store: conflict")

// BcryptCost is the bcrypt work factor used for all seeded and created
// credential hashes.
const BcryptCost = 12

// Time helpers: timestamps are stored as RFC3339 UTC text so they sort
// correctly with plain SQL ordering.

func tsUTC(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func parseTS(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("store: parse timestamp %q: %w", s, err)
	}
	return t.UTC(), nil
}

func parseTSOrNull(ns sql.NullString) (*time.Time, error) {
	if !ns.Valid || ns.String == "" {
		return nil, nil
	}
	t, err := parseTS(ns.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// wrapConstraintError maps driver constraint errors onto ErrConflict so
// callers can test with errors.Is.
func wrapConstraintError(op string, err error) error {
	if err == nil {
		return nil
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "unique") || strings.Contains(msg, "constraint"):
		return fmt.Errorf("%w: %s: %w", ErrConflict, op, err)
	default:
		return fmt.Errorf("store: %s: %w", op, err)
	}
}

func isNotFound(err error) bool { return errors.Is(err, sql.ErrNoRows) }

// Category is a product category.
type Category struct {
	ID          int64
	Slug        string
	Name        string
	Description string
	Tagline     string
	SortOrder   int
	ImageSpec   string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// CategoryInput carries the writable fields of a category.
type CategoryInput struct {
	Slug        string
	Name        string
	Description string
	Tagline     string
	SortOrder   int
	ImageSpec   string
}

// Product is a catalog item. Monetary values are integer cents.
type Product struct {
	ID                  int64
	Slug                string
	SKU                 string
	Name                string
	Brand               string
	CategoryID          int64
	CategorySlug        string // joined from categories, for display
	CategoryName        string
	Summary             string
	DescriptionMD       string
	PriceCents          int64
	CompareAtPriceCents *int64
	Currency            string
	Stock               int
	LowStockThreshold   int
	Rating              float64
	ReviewCount         int
	IsFeatured          bool
	IsPublished         bool
	ImageSpec           string
	SpecsJSON           string
	CreatedAt           time.Time
	UpdatedAt           time.Time
	DeletedAt           *time.Time
}

// ProductInput carries the writable fields of a product.
type ProductInput struct {
	Slug                string
	SKU                 string
	Name                string
	Brand               string
	CategoryID          int64
	Summary             string
	DescriptionMD       string
	PriceCents          int64
	CompareAtPriceCents *int64
	Currency            string
	Stock               int
	LowStockThreshold   int
	Rating              float64
	ReviewCount         int
	IsFeatured          bool
	IsPublished         bool
	ImageSpec           string
	SpecsJSON           string
}

func (in ProductInput) validate() error {
	if strings.TrimSpace(in.Slug) == "" {
		return errors.New("store: product slug must not be empty")
	}
	if strings.TrimSpace(in.SKU) == "" {
		return errors.New("store: product sku must not be empty")
	}
	if strings.TrimSpace(in.Name) == "" {
		return errors.New("store: product name must not be empty")
	}
	if in.CategoryID <= 0 {
		return errors.New("store: product category_id must be positive")
	}
	if in.PriceCents < 0 {
		return errors.New("store: product price must not be negative")
	}
	if in.CompareAtPriceCents != nil && *in.CompareAtPriceCents < in.PriceCents {
		return errors.New("store: compare-at price must be >= price")
	}
	if in.Stock < 0 {
		return errors.New("store: product stock must not be negative")
	}
	if in.LowStockThreshold < 0 {
		return errors.New("store: low stock threshold must not be negative")
	}
	if in.Rating < 0 || in.Rating > 5 {
		return errors.New("store: rating must be within [0,5]")
	}
	if in.ReviewCount < 0 {
		return errors.New("store: review count must not be negative")
	}
	if in.Currency == "" {
		in.Currency = "USD"
	}
	return nil
}

// Customer is a storefront shopper account.
type Customer struct {
	ID           int64
	Email        string
	Name         string
	PasswordHash string
	Phone        string
	AddressJSON  string
	CreatedAt    time.Time
	LastLoginAt  *time.Time
	// Locked marks an account the administration has suspended: locked
	// customers are refused at sign-in and cannot be given new sessions.
	Locked       bool
	LockedAt     *time.Time
	LockedReason string
}

// CustomerInput carries the writable fields of a customer.
type CustomerInput struct {
	Email        string
	Name         string
	PasswordHash string
	Phone        string
	AddressJSON  string
}

// Admin is a back-office user.
type Admin struct {
	ID             int64
	Email          string
	Name           string
	PasswordHash   string
	Role           string
	FailedAttempts int
	LockedUntil    *time.Time
	CreatedAt      time.Time
	LastLoginAt    *time.Time
}

// Session is a server-side session row.
type Session struct {
	ID         string
	Kind       string // admin | customer | cart
	AdminID    *int64
	CustomerID *int64
	CSRFToken  string
	ExpiresAt  time.Time
	CreatedAt  time.Time
	IP         string
	UserAgent  string
}

// Order status values.
const (
	OrderStatusPending   = "pending"
	OrderStatusPaid      = "paid"
	OrderStatusPacked    = "packed"
	OrderStatusShipped   = "shipped"
	OrderStatusDelivered = "delivered"
	OrderStatusCancelled = "cancelled"
	OrderStatusRefunded  = "refunded"
)

// orderStatuses is the CHECK-constraint domain.
var orderStatuses = map[string]bool{
	OrderStatusPending: true, OrderStatusPaid: true, OrderStatusPacked: true,
	OrderStatusShipped: true, OrderStatusDelivered: true,
	OrderStatusCancelled: true, OrderStatusRefunded: true,
}

// Order is a purchase with its immutable line items.
type Order struct {
	ID             int64
	Number         string
	CustomerID     *int64
	Email          string
	Status         string
	SubtotalCents  int64
	ShippingCents  int64
	TaxCents       int64
	TotalCents     int64
	Currency       string
	PaymentRef     string
	ShippingJSON   string
	Notes          string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	PlacedAt       *time.Time
	DiscountCents  int64
	CouponCode     string
	DeliveryMethod string
	Items          []OrderItem
}

// OrderItem snapshots a purchased product line.
type OrderItem struct {
	ID             int64
	OrderID        int64
	ProductID      *int64
	ProductName    string
	SKU            string
	UnitPriceCents int64
	Quantity       int
	LineTotalCents int64
}

// AuditEntry is one administrative audit record.
type AuditEntry struct {
	ID         int64
	Actor      string
	Action     string
	Entity     string
	EntityID   string
	DetailJSON string
	CreatedAt  time.Time
}

// Setting is a site configuration value with a declared type.
type Setting struct {
	Key       string
	Value     string
	Type      string
	UpdatedAt time.Time
}

// LowStockProduct is a product at or below its low-stock threshold.
type LowStockProduct struct {
	ID           int64
	Name         string
	SKU          string
	Brand        string
	Stock        int
	Threshold    int
	PriceCents   int64
	CategoryName string
}

// nowUTC is the single source of "now" for repository timestamps.
func nowUTC() time.Time { return time.Now().UTC() }
