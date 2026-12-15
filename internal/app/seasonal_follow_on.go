package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/store"
)

// A seasonal coffee's follow-on is the coffee its subscribers move to when it
// is archived: the "similar roast" the terms promise when a seasonal coffee
// runs out. Archiving checks that every live subscription has somewhere to go
// (CatalogService.UpdateProductStatus); the move itself runs after, one
// subscription at a time (SubscriptionService.MoveToFollowOn), so a renewal
// in flight holds up only its own subscription.

// FollowOnUnmatchedError refuses a follow-on that has no variant with the same
// options as one a subscriber is on. Its message names those variants, the
// only place staff see which grind or size is missing.
type FollowOnUnmatchedError struct {
	FollowOn string
	SKUs     []string
}

func (e *FollowOnUnmatchedError) Error() string {
	return fmt.Sprintf("%s has no matching grind and size for subscribers on %s: add it, or choose another follow-on coffee",
		e.FollowOn, strings.Join(e.SKUs, ", "))
}

// Unwrap lets callers match with errors.Is(err, ErrFollowOnUnmatched).
func (e *FollowOnUnmatchedError) Unwrap() error { return ErrFollowOnUnmatched }

// matchFollowOnVariant returns the variant in candidates with exactly from's
// options, compared without case or surrounding space, that a subscriber may
// be moved to: not archived and on sale to retail. The first in candidates'
// order wins if several match.
func matchFollowOnVariant(from domain.VariantOptions, candidates []domain.VariantOptions) (uuid.UUID, bool) {
	norm := func(m map[string]string) map[string]string {
		out := make(map[string]string, len(m))
		for k, v := range m {
			out[strings.ToLower(strings.TrimSpace(k))] = strings.ToLower(strings.TrimSpace(v))
		}
		return out
	}
	want := norm(from.Options)
	for _, c := range candidates {
		if c.Archived || !c.RetailAvailable {
			continue
		}
		got := norm(c.Options)
		if len(got) != len(want) {
			continue
		}
		same := true
		for k, v := range want {
			if got[k] != v {
				same = false
				break
			}
		}
		if same {
			return c.VariantID, true
		}
	}
	return uuid.Nil, false
}

// followOnTargets maps each of variantIDs (variants of from) to the follow-on
// variant with the same options. Errors: ErrFollowOnNotSubscribable when the
// follow-on is not an active product open to subscriptions, and
// *FollowOnUnmatchedError naming the variants with no match.
func followOnTargets(ctx context.Context, tx pgx.Tx, catalog *store.CatalogStore, fromID, followOnID uuid.UUID, variantIDs []uuid.UUID) (map[uuid.UUID]uuid.UUID, error) {
	followOn, err := catalog.GetProductByID(ctx, tx, followOnID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrFollowOnNotSubscribable
	}
	if err != nil {
		return nil, fmt.Errorf("follow-on product: %w", err)
	}
	if followOn.Status != domain.ProductStatusActive || !followOn.Subscribable {
		return nil, ErrFollowOnNotSubscribable
	}
	fromOpts, err := catalog.ListVariantOptionsByProduct(ctx, tx, fromID)
	if err != nil {
		return nil, err
	}
	toOpts, err := catalog.ListVariantOptionsByProduct(ctx, tx, followOnID)
	if err != nil {
		return nil, err
	}
	byID := make(map[uuid.UUID]domain.VariantOptions, len(fromOpts))
	for _, o := range fromOpts {
		byID[o.VariantID] = o
	}

	targets := make(map[uuid.UUID]uuid.UUID, len(variantIDs))
	var unmatched []string
	for _, id := range variantIDs {
		if _, done := targets[id]; done {
			continue
		}
		from, ok := byID[id]
		var to uuid.UUID
		if ok {
			to, ok = matchFollowOnVariant(from, toOpts)
		}
		if !ok {
			v, err := catalog.GetVariantByID(ctx, tx, id)
			if err != nil {
				return nil, fmt.Errorf("unmatched variant %s: %w", id, err)
			}
			unmatched = append(unmatched, v.SKU)
			targets[id] = uuid.Nil
			continue
		}
		targets[id] = to
	}
	if len(unmatched) > 0 {
		return nil, &FollowOnUnmatchedError{FollowOn: followOn.Title, SKUs: unmatched}
	}
	return targets, nil
}

// checkFollowOnReady refuses to archive a product whose live subscribers would
// be stranded: a seasonal coffee with subscribers and no follow-on, or a
// follow-on that cannot take every one of them. A year-round coffee with no
// follow-on archives as it always has, its subscribers renewing on.
func (s *CatalogService) checkFollowOnReady(ctx context.Context, tx pgx.Tx, product *domain.Product) error {
	if s.subscriptions == nil {
		return fmt.Errorf("archive product: catalog service not wired with subscriptions")
	}
	subs, err := s.subscriptions.ListLiveByProduct(ctx, tx, product.ID)
	if err != nil {
		return fmt.Errorf("archive product: %w", err)
	}
	if len(subs) == 0 {
		return nil
	}
	if product.FollowOnProductID == nil {
		seasonal, err := s.catalog.ProductIsSeasonal(ctx, tx, product.ID)
		if err != nil {
			return fmt.Errorf("archive product: %w", err)
		}
		if seasonal {
			return ErrSeasonalNeedsFollowOn
		}
		return nil
	}
	variantIDs := make([]uuid.UUID, 0, len(subs))
	for _, sub := range subs {
		variantIDs = append(variantIDs, sub.VariantID)
	}
	_, err = followOnTargets(ctx, tx, s.catalog, product.ID, *product.FollowOnProductID, variantIDs)
	return err
}

// UpdateProductFollowOn sets, or with nil clears, the coffee a product's
// subscribers move to when it is archived. Errors: ErrProductNotFound,
// ErrFollowOnSelf, ErrFollowOnNotSubscribable (an archived follow-on).
// Whether the follow-on has every grind and size is checked at archive time,
// when the subscribers it must take are known.
func (s *CatalogService) UpdateProductFollowOn(ctx context.Context, tx pgx.Tx, id uuid.UUID, followOn *uuid.UUID, actor Actor) (*domain.Product, error) {
	if followOn != nil && *followOn == id {
		return nil, ErrFollowOnSelf
	}
	if followOn != nil {
		target, err := s.catalog.GetProductByID(ctx, tx, *followOn)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrProductNotFound
		}
		if err != nil {
			return nil, fmt.Errorf("follow-on product: %w", err)
		}
		if target.Status == domain.ProductStatusArchived {
			return nil, ErrFollowOnNotSubscribable
		}
	}
	product, err := s.catalog.UpdateProductFollowOn(ctx, tx, id, followOn)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrProductNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("update product follow-on: %w", err)
	}
	meta := map[string]any{"follow_on_product_id": nil}
	if followOn != nil {
		meta["follow_on_product_id"] = followOn.String()
	}
	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditProductUpdated,
		ResourceType: "product",
		ResourceID:   product.ID,
		After:        product,
		Metadata:     meta,
	}); err != nil {
		return nil, fmt.Errorf("audit product follow-on: %w", err)
	}
	return product, nil
}

// FollowOnSubscriptions lists the subscriptions an archived product's
// follow-on should take: its live subscriptions, when it is archived and has a
// follow-on. Empty otherwise, so a product put back on sale moves no one.
func (s *SubscriptionService) FollowOnSubscriptions(ctx context.Context, tx pgx.Tx, productID uuid.UUID) ([]uuid.UUID, error) {
	product, err := s.catalog.GetProductByID(ctx, tx, productID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("follow-on subscriptions: %w", err)
	}
	if product.Status != domain.ProductStatusArchived || product.FollowOnProductID == nil {
		return nil, nil
	}
	subs, err := s.subscriptions.ListLiveByProduct(ctx, tx, productID)
	if err != nil {
		return nil, fmt.Errorf("follow-on subscriptions: %w", err)
	}
	ids := make([]uuid.UUID, 0, len(subs))
	for _, sub := range subs {
		ids = append(ids, sub.ID)
	}
	return ids, nil
}

// MoveToFollowOn moves one subscription off an archived product onto the same
// grind and size of its follow-on, and returns the notice for the
// subscriber's email. Nil, nil when there is nothing to move: the
// subscription has ended, is no longer on the product, or the product is back
// on sale or lost its follow-on.
//
// ErrSubscriptionRenewing when a charge is in flight or due (a renewal, or a
// past-due retry): changing the coffee between a charge that timed out and its
// retry would make the retry a reused idempotency key with a different amount,
// as customerCanChange explains. The caller tries again once it has settled.
func (s *SubscriptionService) MoveToFollowOn(ctx context.Context, tx pgx.Tx, subID, productID uuid.UUID, actor Actor, meta map[string]any) (*SubscriptionChangeNotice, error) {
	if s.catalog == nil || s.pricing == nil {
		return nil, fmt.Errorf("move to follow-on: service not wired with catalog/pricing")
	}
	sub, err := s.subscriptions.Lock(ctx, tx, subID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("move to follow-on: %w", err)
	}
	switch sub.Status {
	case domain.SubscriptionStatusActive, domain.SubscriptionStatusPaused, domain.SubscriptionStatusPastDue:
	default:
		return nil, nil
	}
	oldVariant, oldPrice, err := s.variantWithPrice(ctx, tx, sub.VariantID)
	if err != nil {
		return nil, fmt.Errorf("move to follow-on: current variant: %w", err)
	}
	if oldVariant.ProductID != productID {
		return nil, nil
	}
	product, err := s.catalog.GetProductByID(ctx, tx, productID)
	if err != nil {
		return nil, fmt.Errorf("move to follow-on: product: %w", err)
	}
	if product.Status != domain.ProductStatusArchived || product.FollowOnProductID == nil {
		return nil, nil
	}

	now := time.Now()
	if renewalHeld(sub, now) {
		return nil, ErrSubscriptionRenewing
	}
	if sub.Status != domain.SubscriptionStatusPaused && !sub.NextOrderAt.After(now) {
		return nil, ErrSubscriptionRenewing
	}

	targets, err := followOnTargets(ctx, tx, s.catalog, productID, *product.FollowOnProductID, []uuid.UUID{sub.VariantID})
	if err != nil {
		return nil, err
	}
	newVariantID := targets[sub.VariantID]
	_, newPrice, err := s.variantWithPrice(ctx, tx, newVariantID)
	if err != nil {
		return nil, fmt.Errorf("move to follow-on: new variant: %w", err)
	}
	newVariant, err := s.catalog.GetVariantByID(ctx, tx, newVariantID)
	if err != nil {
		return nil, fmt.Errorf("move to follow-on: new variant: %w", err)
	}

	after, err := s.subscriptions.UpdateVariant(ctx, tx, sub.ID, newVariantID)
	if err != nil {
		return nil, fmt.Errorf("move to follow-on: %w", err)
	}
	m := map[string]any{
		"seasonal_follow_on": true,
		"from_product_id":    productID,
		"to_product_id":      *product.FollowOnProductID,
		"old_variant_id":     oldVariant.ID,
		"new_variant_id":     newVariantID,
		"old_variant_sku":    oldVariant.SKU,
		"new_variant_sku":    newVariant.SKU,
		"old_price":          oldPrice,
		"new_price":          newPrice,
	}
	for k, v := range meta {
		m[k] = v
	}
	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditSubscriptionVariantChanged,
		ResourceType: "subscription",
		ResourceID:   sub.ID,
		After:        after,
		Metadata:     m,
	}); err != nil {
		return nil, fmt.Errorf("audit subscription follow-on: %w", err)
	}
	return &SubscriptionChangeNotice{
		SubscriptionID: sub.ID,
		CustomerID:     sub.CustomerID,
		FollowOn:       true,
		OldVariantID:   &oldVariant.ID,
		NewVariantID:   &newVariantID,
	}, nil
}

// CountLiveOnProduct is how many subscriptions still renew on a product: the
// subscribers its follow-on would take if it were archived now.
func (s *SubscriptionService) CountLiveOnProduct(ctx context.Context, tx pgx.Tx, productID uuid.UUID) (int, error) {
	subs, err := s.subscriptions.ListLiveByProduct(ctx, tx, productID)
	if err != nil {
		return 0, fmt.Errorf("count live subscriptions: %w", err)
	}
	return len(subs), nil
}
