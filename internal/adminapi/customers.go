package adminapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"nexus/internal/store"
)

// customerView is the console representation of a shopper. The password hash
// is never rendered.
type customerView struct {
	ID           int64           `json:"id"`
	Email        string          `json:"email"`
	Name         string          `json:"name"`
	Phone        string          `json:"phone"`
	Address      json.RawMessage `json:"address"`
	Locked       bool            `json:"locked"`
	LockedAt     *time.Time      `json:"locked_at,omitempty"`
	LockedReason string          `json:"locked_reason,omitempty"`
	CreatedAt    time.Time       `json:"created_at"`
	LastLoginAt  *time.Time      `json:"last_login_at,omitempty"`
	// LifetimeCents and OrderCount are filled in for the detail endpoint.
	LifetimeCents *int64      `json:"lifetime_value_cents,omitempty"`
	Lifetime      string      `json:"lifetime_value,omitempty"`
	OrderCount    *int        `json:"order_count"`
	AverageCents  *int64      `json:"average_order_cents,omitempty"`
	Orders        []orderView `json:"orders"`
}

func (a *API) customerView(c *store.Customer) *customerView {
	var addr json.RawMessage
	if raw, err := json.Marshal(json.RawMessage(orEmpty(c.AddressJSON))); err == nil {
		addr = json.RawMessage(raw)
	} else {
		addr = json.RawMessage("{}")
	}
	return &customerView{
		ID: c.ID, Email: c.Email, Name: c.Name, Phone: c.Phone, Address: addr,
		Locked: c.Locked, LockedAt: c.LockedAt, LockedReason: c.LockedReason,
		CreatedAt: c.CreatedAt, LastLoginAt: c.LastLoginAt,
	}
}

// ListCustomers GET /admin/api/customers
func (a *API) ListCustomers(w http.ResponseWriter, r *http.Request) {
	search := strings.TrimSpace(r.URL.Query().Get("q"))
	pageNo := queryInt(r, "page", 1)
	pageSize := clampInt(queryInt(r, "per_page", 20), 1, 200)
	if search != "" && len(search) > 120 {
		writeError(w, http.StatusBadRequest, "bad_request", "The search term is too long.")
		return
	}
	customers, total, err := a.st.ListCustomers(r.Context(), search, pageNo, pageSize)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	views := make([]customerView, 0, len(customers))
	for i := range customers {
		views = append(views, *a.customerView(&customers[i]))
	}
	writePage(w, http.StatusOK, views, total, pageNo, pageSize,
		map[string]any{"q": search})
}

// GetCustomer GET /admin/api/customers/{id}
func (a *API) GetCustomer(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	c, err := a.st.GetCustomer(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	view := a.customerView(c)

	lifetime, err := a.st.CustomerLifetimeValue(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	orders, err := a.st.ListOrdersByCustomer(r.Context(), id, 50)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	view.LifetimeCents = &lifetime
	view.Lifetime = formatCents(lifetime, "USD")
	view.OrderCount = ptr(len(orders))
	view.Orders = []orderView{}
	if len(orders) > 0 {
		var sum int64
		for _, o := range orders {
			if o.Status == store.OrderStatusCancelled || o.Status == store.OrderStatusRefunded {
				continue
			}
			sum += o.TotalCents
		}
		counted := 0
		for _, o := range orders {
			if o.Status != store.OrderStatusCancelled && o.Status != store.OrderStatusRefunded {
				counted++
			}
		}
		if counted > 0 {
			avg := lifetime / int64(counted)
			view.AverageCents = &avg
		}
		view.Orders = make([]orderView, 0, len(orders))
		for i := range orders {
			view.Orders = append(view.Orders, *a.orderView(&orders[i], c.Name, false))
		}
	}
	writeData(w, http.StatusOK, view)
}

// customerRequest is the write payload for a shopper.
type customerRequest struct {
	Email    *string         `json:"email"`
	Name     *string         `json:"name"`
	Password *string         `json:"password"`
	Phone    *string         `json:"phone"`
	Address  json.RawMessage `json:"address"`
}

// validateCustomer merges and validates a customer write. cur is nil when
// creating.
func (a *API) validateCustomer(r *http.Request, req customerRequest, cur *store.Customer) (store.CustomerInput, string, ValidationErrors) {
	var v validator
	in := store.CustomerInput{}
	if cur != nil {
		in.Email, in.Name, in.Phone, in.AddressJSON = cur.Email, cur.Name, cur.Phone, cur.AddressJSON
	}

	if req.Email != nil {
		in.Email = validateEmail(&v, "email", *req.Email, true)
	} else if cur == nil {
		v.Add("email", "is required")
	}
	if req.Name != nil {
		in.Name = validateText(&v, "name", *req.Name, true, maxNameLen)
	} else if cur == nil {
		v.Add("name", "is required")
	}
	if req.Phone != nil {
		phone := strings.TrimSpace(*req.Phone)
		if phone != "" {
			if len(phone) > 40 || strings.ContainsAny(phone, "\n\t") {
				v.Add("phone", "must be at most 40 characters without line breaks")
			}
		}
		in.Phone = phone
	}
	password := ""
	if req.Password != nil {
		password = *req.Password
	}
	if cur == nil {
		// A new account needs a credential: either an operator-supplied one
		// or a generated temporary password.
		if strings.TrimSpace(password) == "" {
			generated, err := tempPassword()
			if err != nil {
				v.Add("password", "%s", err.Error())
			}
			password = generated
			if password != "" {
				r.Header.Set("X-Nexus-Temporary-Password", password)
			}
		}
		if validatePasswordStrength(&v, password) == nil {
			in.PasswordHash = hashPassword(password)
		}
	} else if password != "" {
		if validatePasswordStrength(&v, password) == nil {
			in.PasswordHash = hashPassword(password)
		}
	}
	if len(req.Address) > 0 {
		var addr map[string]any
		dec := json.NewDecoder(strings.NewReader(string(req.Address)))
		dec.UseNumber()
		if err := dec.Decode(&addr); err != nil {
			v.Add("address", "must be a JSON object")
		} else if addr == nil {
			v.Add("address", "must be a JSON object")
		} else {
			in.AddressJSON = compactJSON(string(req.Address))
		}
	}

	if cur == nil || (req.Email != nil && *req.Email != cur.Email) {
		if in.Email != "" {
			taken, err := a.st.CustomerEmailTaken(r.Context(), in.Email, idOfCustomer(cur))
			if err != nil {
				v.AddIf("email", err)
			} else if taken {
				v.Add("email", "is already registered")
			}
		}
	}

	if err := v.check(); err != nil {
		return in, password, err
	}
	return in, password, nil
}

func idOfCustomer(c *store.Customer) int64 {
	if c == nil {
		return 0
	}
	return c.ID
}

// CreateCustomer POST /admin/api/customers
func (a *API) CreateCustomer(w http.ResponseWriter, r *http.Request) {
	var req customerRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	in, password, errs := a.validateCustomer(r, req, nil)
	if errs != nil {
		writeValidation(w, "customer", errs)
		return
	}
	created, err := a.st.CreateCustomer(r.Context(), in)
	if err != nil {
		writeStoreError(w, r, a.conflictAsFieldError(err))
		return
	}
	a.audit(r, "customer.created", "customer", idString(created.ID), map[string]any{
		"email": created.Email, "password_supplied": password != "",
	})
	writeData(w, http.StatusCreated, a.customerView(created))
}

// UpdateCustomer PATCH /admin/api/customers/{id}
func (a *API) UpdateCustomer(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	cur, err := a.st.GetCustomer(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	var req customerRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	in, _, errs := a.validateCustomer(r, req, cur)
	if errs != nil {
		writeValidation(w, "customer", errs)
		return
	}
	updated, err := a.st.UpdateCustomer(r.Context(), id, in)
	if err != nil {
		writeStoreError(w, r, a.conflictAsFieldError(err))
		return
	}
	a.audit(r, "customer.updated", "customer", idString(id), map[string]any{
		"email": updated.Email, "password_reset": req.Password != nil && *req.Password != "",
	})
	writeData(w, http.StatusOK, a.customerView(updated))
}

// lockRequest is the payload of the lock/unlock endpoint.
type lockRequest struct {
	Locked *bool  `json:"locked"`
	Reason string `json:"reason"`
}

// LockCustomer POST /admin/api/customers/{id}/lock
//
// locked defaults to true. A locked shopper is refused at sign-in.
func (a *API) LockCustomer(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var req lockRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	locked := true
	if req.Locked != nil {
		locked = *req.Locked
	}
	var v validator
	reason := ""
	if locked {
		reason = validateText(&v, "reason", req.Reason, true, maxReasonLen)
	} else {
		reason = strings.TrimSpace(req.Reason)
	}
	if err := v.check(); err != nil {
		writeValidation(w, "customer.lock", err)
		return
	}
	if _, err := a.st.GetCustomer(r.Context(), id); err != nil {
		writeStoreError(w, r, err)
		return
	}
	c, err := a.st.SetCustomerLocked(r.Context(), id, locked, reason)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	action := "customer.unlocked"
	if locked {
		action = "customer.locked"
	}
	a.audit(r, action, "customer", idString(id), map[string]any{
		"email": c.Email, "reason": reason,
	})
	writeData(w, http.StatusOK, a.customerView(c))
}

// validatePasswordStrength enforces the operator-facing password policy. It
// records field errors on v and returns them; a nil result means the password
// satisfies the policy.
func validatePasswordStrength(v *validator, password string) ValidationErrors {
	if len(password) < 10 {
		v.Add("password", "must be at least 10 characters")
		return v.Err()
	}
	if len(password) > 200 {
		v.Add("password", "must be at most 200 characters")
		return v.Err()
	}
	var letter, digit bool
	for _, r := range password {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
			letter = true
		case r >= '0' && r <= '9':
			digit = true
		}
	}
	if !letter || !digit {
		v.Add("password", "must contain at least one letter and one digit")
	}
	return v.Err()
}

// tempPassword generates a memorable temporary credential for an account
// created without one, so support can hand it over and the shopper can change
// it on first sign-in.
func tempPassword() (string, error) {
	const alphabet = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	buf := make([]byte, 14)
	if _, err := cryptoRandRead(buf); err != nil {
		return "", fmt.Errorf("a random password could not be generated; supply one")
	}
	var b strings.Builder
	for _, c := range buf {
		b.WriteByte(alphabet[int(c)%len(alphabet)])
	}
	b.WriteString("#N7")
	return b.String(), nil
}
