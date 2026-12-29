-- +goose Up
--
-- deleted_at hides an address its customer deleted but that something still
-- needs. orders, carts and subscriptions reference addresses ON DELETE
-- RESTRICT, because a past order has to keep saying where it went, so deleting
-- a used address failed with a foreign key error. An address nothing points at
-- is still deleted outright; this is only set on the ones that cannot be.
--
-- Customer-scoped address queries filter on it. GetAddressByID, which resolves
-- the address on an existing order or subscription, deliberately does not.
ALTER TABLE addresses ADD COLUMN deleted_at timestamptz;

-- +goose Down
-- Addresses hidden while this was applied become visible to customers again.
ALTER TABLE addresses DROP COLUMN deleted_at;
