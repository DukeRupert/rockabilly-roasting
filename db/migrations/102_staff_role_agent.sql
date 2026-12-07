-- +goose Up
--
-- The agent role: a staff account that is a program, not a person (the shop
-- computer's Claude agent). It holds API tokens and acts only through them;
-- it can never sign in to the admin (StaffLogin and the invite flow refuse
-- it). Its grants are in platform/auth.rolePermissions.
--
-- staff.role's CHECK was declared inline in 003_staff.sql, so Postgres named
-- it staff_role_check.

ALTER TABLE staff DROP CONSTRAINT staff_role_check;
ALTER TABLE staff ADD CONSTRAINT staff_role_check
    CHECK (role IN ('admin', 'fulfillment', 'finance', 'catalog', 'support', 'agent'));

-- +goose Down
ALTER TABLE staff DROP CONSTRAINT staff_role_check;
ALTER TABLE staff ADD CONSTRAINT staff_role_check
    CHECK (role IN ('admin', 'fulfillment', 'finance', 'catalog', 'support'));
