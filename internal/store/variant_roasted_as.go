package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ListVariantRoastedAsByProduct returns, for each of a product's variants that
// is a bag of another coffee, that coffee's product ID. Variants that roast as
// their own product are absent from the map.
func (s *CatalogStore) ListVariantRoastedAsByProduct(ctx context.Context, tx pgx.Tx, productID uuid.UUID) (map[uuid.UUID]uuid.UUID, error) {
	rows, err := tx.Query(ctx,
		`SELECT ra.variant_id, ra.product_id
		   FROM variant_roasted_as ra
		   JOIN variants v ON v.id = ra.variant_id
		  WHERE v.product_id = $1`,
		productID,
	)
	if err != nil {
		return nil, fmt.Errorf("list variant roasted-as: %w", err)
	}
	defer rows.Close()
	out := make(map[uuid.UUID]uuid.UUID)
	for rows.Next() {
		var variantID, coffeeID uuid.UUID
		if err := rows.Scan(&variantID, &coffeeID); err != nil {
			return nil, fmt.Errorf("scan variant roasted-as: %w", err)
		}
		out[variantID] = coffeeID
	}
	return out, rows.Err()
}

// GetVariantRoastedAs returns the coffee a variant is linked to, or nil when it
// roasts as its own product.
func (s *CatalogStore) GetVariantRoastedAs(ctx context.Context, tx pgx.Tx, variantID uuid.UUID) (*uuid.UUID, error) {
	var coffeeID uuid.UUID
	err := tx.QueryRow(ctx, `SELECT product_id FROM variant_roasted_as WHERE variant_id = $1`, variantID).Scan(&coffeeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get variant roasted-as: %w", err)
	}
	return &coffeeID, nil
}

// SetVariantRoastedAs links a variant to the coffee it is a bag of.
func (s *CatalogStore) SetVariantRoastedAs(ctx context.Context, tx pgx.Tx, variantID, coffeeID uuid.UUID) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO variant_roasted_as (variant_id, product_id)
		 VALUES ($1, $2)
		 ON CONFLICT (variant_id) DO UPDATE SET product_id = EXCLUDED.product_id, updated_at = now()`,
		variantID, coffeeID,
	)
	if err != nil {
		return fmt.Errorf("set variant roasted-as: %w", err)
	}
	return nil
}

// ClearVariantRoastedAs removes a variant's link, so it roasts as its own
// product again. Clearing a variant with no link is not an error.
func (s *CatalogStore) ClearVariantRoastedAs(ctx context.Context, tx pgx.Tx, variantID uuid.UUID) error {
	if _, err := tx.Exec(ctx, `DELETE FROM variant_roasted_as WHERE variant_id = $1`, variantID); err != nil {
		return fmt.Errorf("clear variant roasted-as: %w", err)
	}
	return nil
}
