-- +goose Up
--
-- Two new customer emails from the ads-launch spec, and the marks that keep
-- each from going twice.
--
-- orders.first_delivery_emailed_at: the "Your coffee's here" email for a
-- subscription signup order. Two jobs can send it (on delivery, and five days
-- after shipping when no delivery is reported); the first to claim this
-- column sends, the other finds it set.
--
-- subscriptions.heads_up_for: the next_order_at a renewal heads-up was sent
-- for. A skip or pause moves next_order_at, so the new date gets its own
-- heads-up; the same date never gets two.

ALTER TABLE orders ADD COLUMN first_delivery_emailed_at timestamptz;
ALTER TABLE subscriptions ADD COLUMN heads_up_for timestamptz;

-- +goose Down
ALTER TABLE subscriptions DROP COLUMN heads_up_for;
ALTER TABLE orders DROP COLUMN first_delivery_emailed_at;
