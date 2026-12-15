-- +goose Up
--
-- products.follow_on_product_id: the coffee a seasonal product's subscribers
-- move to when the product is archived. The terms promise seasonal
-- subscribers "a similar roast" when theirs runs out; archiving a product with
-- a follow-on moves every live subscription on it to the follow-on's variant
-- with the same options (grind, size), and emails each subscriber.
--
-- ON DELETE SET NULL: products are archived, not deleted, but a hard delete of
-- the follow-on must not take the seasonal product with it.
ALTER TABLE products
    ADD COLUMN follow_on_product_id uuid REFERENCES products(id) ON DELETE SET NULL,
    ADD CONSTRAINT products_follow_on_not_self CHECK (follow_on_product_id <> id);

-- +goose Down
ALTER TABLE products
    DROP CONSTRAINT products_follow_on_not_self,
    DROP COLUMN follow_on_product_id;
