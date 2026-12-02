-- +goose Up

-- max_discount_cents caps what a percentage discount takes off one order, so
-- "50% off" can't take $60 off a big first box. NULL means no cap. A fixed
-- amount is its own cap and never has one.
ALTER TABLE discounts ADD COLUMN max_discount_cents int
    CONSTRAINT discounts_max_discount_positive CHECK (max_discount_cents > 0);

-- free_shipping waives the shipping charge on the order the code is used on,
-- on top of the discount itself. With once-per-customer usage that is one
-- free box per customer, tied to the code.
ALTER TABLE discounts ADD COLUMN free_shipping boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE discounts DROP COLUMN free_shipping;
ALTER TABLE discounts DROP COLUMN max_discount_cents;
