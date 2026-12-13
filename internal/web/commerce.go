package web

import "nexus/internal/shop"

// registerCommerceRoutes mounts the public shopping surface: carts, checkout,
// orders and customer accounts.
//
// These routes are deliberately public (an anonymous shopper must be able to
// buy) but every state-changing handler verifies the CSRF double-submit token
// issued with the cart cookie, and the auth/checkout endpoints sit behind a
// per-IP token bucket. They are registered through public() so the route audit
// sees them and cannot be shadowed by the admin guard.
func (rt *router) registerCommerceRoutes(api *shop.API) {
	rt.public("GET /api/cart", api.GetCart)
	rt.public("POST /api/cart/items", api.AddItem)
	rt.public("PATCH /api/cart/items/{line_id}", api.UpdateItem)
	rt.public("DELETE /api/cart/items/{line_id}", api.RemoveItem)
	rt.public("POST /api/cart/coupon", api.ApplyCoupon)
	rt.public("DELETE /api/cart/coupon", api.RemoveCoupon)
	rt.public("POST /api/cart/merge", api.MergeCart)
	rt.public("POST /api/cart/delivery", api.SetDelivery)
	rt.public("DELETE /api/cart", api.ClearCart)

	rt.public("GET /api/checkout", api.GetCheckout)
	rt.public("POST /api/checkout", api.PostCheckout)
	rt.public("POST /api/checkout/confirm", api.ConfirmCheckout)

	rt.public("GET /api/orders", api.ListOrders)
	rt.public("GET /api/orders/{number}", api.ShowOrder)
	rt.public("POST /api/orders/{number}/cancel", api.CancelOrder)

	rt.public("POST /api/register", api.RegisterAccount)
	rt.public("POST /api/login", api.Login)
	rt.public("POST /api/logout", api.Logout)
	rt.public("GET /api/account", api.Account)
}
