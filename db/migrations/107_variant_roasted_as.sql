-- +goose Up
--
-- variant_roasted_as: the coffee a variant is a bag of, when that coffee is a
-- different product. The wholesale "Retail 12oz Bags" product sells one
-- variant per flavour (RB-CT-WB is Chop Top), and the roast forecast has to
-- add those pounds to Chop Top's line rather than to a line of its own. A
-- variant with no row here roasts as its own product.
--
-- It lives beside the variant rather than on it, as variant_pick_rules does,
-- so the dozens of sqlc queries that select variant columns are untouched.
--
-- ON DELETE CASCADE on product_id: products are archived, not deleted, but a
-- hard delete of the coffee should drop the link, and the variant then reads
-- as its own product again rather than blocking the delete.
CREATE TABLE variant_roasted_as (
    variant_id  uuid PRIMARY KEY REFERENCES variants(id) ON DELETE CASCADE,
    product_id  uuid NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX variant_roasted_as_product_id_idx ON variant_roasted_as (product_id);

-- Backfill the Retail 12oz Bags variants from their SKU code: RB-<CODE>-<GRIND>
-- is a bag of the coffee whose own SKUs start <CODE>- (RB-CT-WB -> CT-12O-WB,
-- Chop Top). Only an unambiguous match is written: a code that belongs to no
-- other product, or to more than one, is left unlinked and stays on its own
-- forecast line, where staff can set it on the product's Variants tab. White-
-- label products are never candidates: they reuse their base coffee's codes.
WITH candidates AS (
    SELECT DISTINCT bag.id AS variant_id, coffee.product_id
    FROM variants bag
    JOIN variants coffee
      ON split_part(coffee.sku, '-', 1) = split_part(bag.sku, '-', 2)
     AND coffee.product_id <> bag.product_id
     AND coffee.sku NOT LIKE 'RB-%'
    JOIN products p ON p.id = coffee.product_id
    WHERE bag.sku LIKE 'RB-%'
      AND p.status <> 'archived'
      AND COALESCE(p.metadata->>'source', '') <> 'white_label_onboarding'
),
unambiguous AS (
    SELECT variant_id, (array_agg(product_id))[1] AS product_id
    FROM candidates
    GROUP BY variant_id
    HAVING count(*) = 1
)
INSERT INTO variant_roasted_as (variant_id, product_id)
SELECT variant_id, product_id FROM unambiguous;

-- +goose Down
DROP TABLE variant_roasted_as;
