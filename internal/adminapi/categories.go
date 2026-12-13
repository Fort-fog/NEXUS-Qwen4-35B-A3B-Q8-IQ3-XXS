package adminapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"nexus/internal/store"
)

// categoryView is the console representation of a category.
type categoryView struct {
	ID          int64           `json:"id"`
	Slug        string          `json:"slug"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Tagline     string          `json:"tagline"`
	SortOrder   int             `json:"sort_order"`
	Products    int             `json:"products"`
	ImageSpec   json.RawMessage `json:"image_spec"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

func (a *API) categoryView(c *store.Category, count int) *categoryView {
	return &categoryView{
		ID: c.ID, Slug: c.Slug, Name: c.Name, Description: c.Description,
		Tagline: c.Tagline, SortOrder: c.SortOrder, Products: count,
		ImageSpec: json.RawMessage(orEmpty(c.ImageSpec)),
		CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
	}
}

// ListCategories GET /admin/api/categories
func (a *API) ListCategories(w http.ResponseWriter, r *http.Request) {
	cats, err := a.st.ListCategories(r.Context())
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	counts, err := a.st.CategoryProductCounts(r.Context())
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	out := make([]categoryView, 0, len(cats))
	for i := range cats {
		out = append(out, *a.categoryView(&cats[i], counts[cats[i].ID]))
	}
	writePage(w, http.StatusOK, out, len(out), 1, len(out), nil)
}

// GetCategory GET /admin/api/categories/{id}
func (a *API) GetCategory(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	c, err := a.st.GetCategory(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	count, err := a.st.CountProductsByCategory(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	writeData(w, http.StatusOK, a.categoryView(c, count))
}

// categoryRequest is the write payload for a category.
type categoryRequest struct {
	Name        *string `json:"name"`
	Slug        *string `json:"slug"`
	Description *string `json:"description"`
	Tagline     *string `json:"tagline"`
	SortOrder   *int    `json:"sort_order"`
	ImageSpec   *string `json:"image_spec"`
}

// mergeCategory validates a category write. cur is nil when creating.
func (a *API) mergeCategory(r *http.Request, req categoryRequest, cur *store.Category) (store.CategoryInput, ValidationErrors) {
	var v validator
	in := store.CategoryInput{}

	if cur != nil {
		in.Slug, in.Name = cur.Slug, cur.Name
		in.Description, in.Tagline = cur.Description, cur.Tagline
		in.SortOrder, in.ImageSpec = cur.SortOrder, cur.ImageSpec
	}

	if req.Name != nil {
		in.Name = validateText(&v, "name", *req.Name, true, maxCategoryName)
	} else if cur == nil {
		v.Add("name", "is required")
	}
	if req.Description != nil {
		in.Description = validateText(&v, "description", *req.Description, false, 2000)
	}
	if req.Tagline != nil {
		in.Tagline = validateText(&v, "tagline", *req.Tagline, false, maxTaglineLen)
	}
	if req.SortOrder != nil {
		in.SortOrder = *req.SortOrder
	}
	validateInt(&v, "sort_order", in.SortOrder, 0, 100000)
	if req.ImageSpec != nil {
		in.ImageSpec = validateImageSpecJSON(&v, "image_spec", *req.ImageSpec)
	}

	// Slug: supplied wins, otherwise derive it from the name.
	supplied := ""
	if req.Slug != nil {
		supplied = validateSlug(&v, "slug", *req.Slug, false)
	}
	if supplied != "" {
		in.Slug = supplied
	} else if cur == nil || in.Slug == "" {
		base := Slugify(in.Name)
		if base == "" {
			v.Add("slug", "could not be derived from the name; supply one explicitly")
		} else {
			uniq, err := uniqueSlug(base, func(s string) (bool, error) {
				return a.st.CategorySlugTaken(r.Context(), s, idOfCategory(cur))
			})
			v.AddIf("slug", err)
			in.Slug = uniq
		}
	}
	if in.Slug != "" {
		taken, err := a.st.CategorySlugTaken(r.Context(), in.Slug, idOfCategory(cur))
		if err != nil {
			v.AddIf("slug", err)
		} else if taken {
			v.Add("slug", "is already used by another category")
		}
	}
	if strings.TrimSpace(in.ImageSpec) == "" {
		in.ImageSpec = `{"palette":["#0B0F1A","#16213E","#E8B34B"],"glyph":"hub","gradient_angle":30}`
	}

	if err := v.check(); err != nil {
		return in, err
	}
	return in, nil
}

func idOfCategory(c *store.Category) int64 {
	if c == nil {
		return 0
	}
	return c.ID
}

// CreateCategory POST /admin/api/categories
func (a *API) CreateCategory(w http.ResponseWriter, r *http.Request) {
	var req categoryRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	in, errs := a.mergeCategory(r, req, nil)
	if errs != nil {
		writeValidation(w, "category", errs)
		return
	}
	created, err := a.st.CreateCategory(r.Context(), in)
	if err != nil {
		writeStoreError(w, r, a.conflictAsFieldError(err))
		return
	}
	a.audit(r, "category.created", "category", idString(created.ID), map[string]any{
		"slug": created.Slug, "name": created.Name,
	})
	writeData(w, http.StatusCreated, a.categoryView(created, 0))
}

// UpdateCategory PATCH /admin/api/categories/{id}
func (a *API) UpdateCategory(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	cur, err := a.st.GetCategory(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	var req categoryRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	in, errs := a.mergeCategory(r, req, cur)
	if errs != nil {
		writeValidation(w, "category", errs)
		return
	}
	updated, err := a.st.UpdateCategory(r.Context(), id, in)
	if err != nil {
		writeStoreError(w, r, a.conflictAsFieldError(err))
		return
	}
	count, err := a.st.CountProductsByCategory(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	a.audit(r, "category.updated", "category", idString(id), map[string]any{
		"slug": updated.Slug, "name": updated.Name, "sort_order": updated.SortOrder,
	})
	writeData(w, http.StatusOK, a.categoryView(updated, count))
}

// DeleteCategory DELETE /admin/api/categories/{id}
//
// Categories are only removed when empty: deleting one that still holds
// products would orphan the catalog, so the request is refused with 409.
func (a *API) DeleteCategory(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	cur, err := a.st.GetCategory(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	count, err := a.st.CountProductsByCategory(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	if count > 0 {
		writeJSON(w, http.StatusConflict, errorEnvelope{Error: errorBody{
			Code: "category_not_empty", Resource: "category", ID: idString(id),
			Message: "Move or delete the products in this category first.",
			Detail:  map[string]any{"products": count},
		}})
		return
	}
	if err := a.st.DeleteCategory(r.Context(), id); err != nil {
		writeStoreError(w, r, err)
		return
	}
	a.audit(r, "category.deleted", "category", idString(id), map[string]any{
		"slug": cur.Slug, "name": cur.Name,
	})
	writeData(w, http.StatusOK, map[string]any{
		"id": id, "deleted": true, "message": "Category deleted.",
	})
}
