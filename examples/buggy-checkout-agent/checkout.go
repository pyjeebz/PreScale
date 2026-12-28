package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

type checkoutRequest struct {
	CartID      string `json:"cart_id"`
	Email       string `json:"email"`
	SKU         string `json:"sku"`
	AmountCents int    `json:"amount_cents"`
}

// checkout charges the customer, then creates the order.
func (s *Shop) checkout(w http.ResponseWriter, r *http.Request) {
	var in checkoutRequest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		replyError(w, http.StatusBadRequest, err)
		return
	}
	if in.CartID == "" || in.SKU == "" || in.AmountCents <= 0 {
		replyError(w, http.StatusBadRequest, errors.New("cart_id, sku and amount_cents are required"))
		return
	}
	chargeID, err := s.charge(r.Context(), in)
	if err != nil {
		replyError(w, http.StatusServiceUnavailable, err)
		return
	}
	orderID, err := s.createOrder(r.Context(), in, chargeID)
	if err != nil {
		replyError(w, http.StatusBadGateway, err)
		return
	}
	reply(w, http.StatusOK, map[string]string{"status": "confirmed", "order_id": orderID, "charge_id": chargeID})
}

const chargeAttempts = 12

// charge takes the payment. It sends an Idempotency-Key, so a repeat can't charge
// twice.
func (s *Shop) charge(ctx context.Context, in checkoutRequest) (string, error) {
	var out struct{ ID string }
	var err error
	for range chargeAttempts {
		err = s.call(ctx, "POST", s.up.Payments+"/v1/charges",
			map[string]string{"Idempotency-Key": "charge-" + in.CartID},
			map[string]any{"amount_cents": in.AmountCents, "email": in.Email}, &out)
		if !hasStatus(err, http.StatusTooManyRequests) {
			return out.ID, err
		}
		// BUG 2, retry storm: a 429 means "slow down", but this asks again at once,
		// ignores Retry-After, and does it up to 12 times. One busy moment becomes
		// 12 times the traffic.
	}
	return "", err
}

const (
	orderAttempts = 2
	orderTimeout  = 250 * time.Millisecond
)

// createOrder records the order with the order service.
func (s *Shop) createOrder(ctx context.Context, in checkoutRequest, chargeID string) (string, error) {
	var out struct{ ID string }
	var err error
	for range orderAttempts {
		attempt, cancel := context.WithTimeout(ctx, orderTimeout)
		// BUG 1, duplicate order: when this times out, the order may already exist and
		// only the reply was late. There is no Idempotency-Key, so the second try
		// creates a second order.
		err = s.call(attempt, "POST", s.up.Orders+"/v1/orders", nil,
			map[string]any{"cart_id": in.CartID, "sku": in.SKU, "charge_id": chargeID}, &out)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			return out.ID, err
		}
	}
	return "", err
}
