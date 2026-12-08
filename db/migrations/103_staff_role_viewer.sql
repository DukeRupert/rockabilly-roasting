-- +goose Up
--
-- The viewer role: a person who looks and changes nothing (marketing). Its
-- grants are in platform/auth.rolePermissions; the admin refuses every write
-- it sends (web.refuseReadOnly).

ALTER TABLE staff DROP CONSTRAINT staff_role_check;
ALTER TABLE staff ADD CONSTRAINT staff_role_check
    CHECK (role IN ('admin', 'fulfillment', 'finance', 'catalog', 'support', 'agent', 'viewer'));

-- +goose Down
-- Fails while any staff row is a viewer; move them to another role first.
ALTER TABLE staff DROP CONSTRAINT staff_role_check;
ALTER TABLE staff ADD CONSTRAINT staff_role_check
    CHECK (role IN ('admin', 'fulfillment', 'finance', 'catalog', 'support', 'agent'));
