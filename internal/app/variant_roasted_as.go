package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
)

// ListVariantRoastedAs returns which of a product's variants are bags of
// another coffee, keyed by variant ID.
func (s *CatalogService) ListVariantRoastedAs(ctx context.Context, tx pgx.Tx, productID uuid.UUID) (map[uuid.UUID]uuid.UUID, error) {
	links, err := s.catalog.ListVariantRoastedAsByProduct(ctx, tx, productID)
	if err != nil {
		return nil, fmt.Errorf("list variant roasted-as: %w", err)
	}
	return links, nil
}

// SetVariantRoastedAs records that a variant is a bag of another coffee, or,
// with a nil coffee, that it roasts as its own product. The roast forecast
// reads the link to count the variant's pounds on that coffee's line.
//
// The coffee must exist, must not be archived, and must not be the variant's
// own product (that is what no link already means). Saving the link a variant
// already has changes nothing and is accepted as it stands, even if that
// coffee has since been archived: the admin row shows an archived link
// selected, and pressing Save on it must not fail or clear it.
func (s *CatalogService) SetVariantRoastedAs(ctx context.Context, tx pgx.Tx, productID, variantID uuid.UUID, coffeeID *uuid.UUID, actor Actor) error {
	v, err := s.catalog.GetVariantByID(ctx, tx, variantID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrVariantNotFound
		}
		return fmt.Errorf("set variant roasted-as: get variant: %w", err)
	}
	if v.ProductID != productID {
		return ErrVariantNotFound
	}

	existing, err := s.catalog.GetVariantRoastedAs(ctx, tx, variantID)
	if err != nil {
		return fmt.Errorf("set variant roasted-as: %w", err)
	}
	if (existing == nil && coffeeID == nil) || (existing != nil && coffeeID != nil && *existing == *coffeeID) {
		return nil
	}

	if coffeeID == nil {
		err = s.catalog.ClearVariantRoastedAs(ctx, tx, variantID)
	} else {
		if *coffeeID == productID {
			return ErrRoastedAsSelf
		}
		coffee, gErr := s.catalog.GetProductByID(ctx, tx, *coffeeID)
		if errors.Is(gErr, pgx.ErrNoRows) {
			return ErrProductNotFound
		}
		if gErr != nil {
			return fmt.Errorf("set variant roasted-as: get coffee: %w", gErr)
		}
		if coffee.Status == domain.ProductStatusArchived {
			return ErrRoastedAsArchived
		}
		err = s.catalog.SetVariantRoastedAs(ctx, tx, variantID, *coffeeID)
	}
	if err != nil {
		return fmt.Errorf("set variant roasted-as: %w", err)
	}

	meta := map[string]any{
		"variant_sku":           v.SKU,
		"roasted_as_product_id": nil,
	}
	if coffeeID != nil {
		meta["roasted_as_product_id"] = coffeeID.String()
	}
	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditVariantRoastedAsUpdated,
		ResourceType: "variant",
		ResourceID:   variantID,
		Metadata:     meta,
	}); err != nil {
		return fmt.Errorf("audit variant roasted-as: %w", err)
	}
	return nil
}
