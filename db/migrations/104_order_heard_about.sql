-- +goose Up
--
-- "Where did you hear about us?" on the order confirmation page: the buyer
-- taps one chip, and the answer is kept on the order it was asked after.
-- The list is the ads-launch spec's; NULL is "not answered". Changing the
-- list means changing this constraint and domain.HeardAboutOptions together.

ALTER TABLE orders ADD COLUMN heard_about text;
ALTER TABLE orders ADD CONSTRAINT orders_heard_about_check
    CHECK (heard_about IN ('instagram_facebook', 'tiktok', 'youtube', 'tv_streaming',
                           'pinterest', 'google', 'friend', 'cafe', 'other'));

-- +goose Down
ALTER TABLE orders DROP CONSTRAINT orders_heard_about_check;
ALTER TABLE orders DROP COLUMN heard_about;
