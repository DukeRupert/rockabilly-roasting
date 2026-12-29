-- +goose Up

-- Who does the work, who has been told it is due, and what they said back.
--
-- Three additions to the equipment service module, all gated behind it like 077
-- and 081, so this is safe on an instance that never switches the module on.

-- A person who services machines. Usually somebody on staff, sometimes an
-- outside technician with no login, which is why this is its own table rather
-- than a flag on staff: the outside case has no staff row to hang it off.
CREATE TABLE technicians (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text NOT NULL,
    -- Blank for our own crew.
    company    text NOT NULL DEFAULT '',
    email      text NOT NULL,
    phone      text NOT NULL DEFAULT '',
    -- Set when this technician is also somebody who can sign in.
    staff_id   uuid REFERENCES staff(id) ON DELETE SET NULL,
    -- Deactivated, never deleted: past notices name them. An inactive
    -- technician gets no mail and their job links stop opening.
    active     boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX technicians_email_idx ON technicians (lower(email));

ALTER TABLE equipment
    -- Who normally looks after this machine. NULL falls back to the shop's
    -- staff notification address.
    ADD COLUMN technician_id uuid REFERENCES technicians(id) ON DELETE SET NULL,
    -- The nameplate photo the details were read from, as an R2 key. Private:
    -- served through a short-lived signed URL, never a public address.
    ADD COLUMN nameplate_photo_key text NOT NULL DEFAULT '';

CREATE INDEX equipment_technician_idx ON equipment (technician_id) WHERE technician_id IS NOT NULL;

-- One "your machines are due" message to one client about one site, however many
-- jobs it covers. The client answers the visit, not each task on it.
CREATE TABLE service_notices (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    customer_id    uuid NOT NULL REFERENCES customers(id) ON DELETE CASCADE,
    address_id     uuid REFERENCES addresses(id) ON DELETE SET NULL,
    technician_id  uuid REFERENCES technicians(id) ON DELETE SET NULL,
    -- What the technician's emailed link is signed over, instead of the notice
    -- id. Replaced whenever the job moves to somebody else, which is what makes
    -- the previous technician's link stop working.
    job_key        uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    -- Each half records its own send, so a retry after one failed does not
    -- repeat the one that landed.
    client_sent_at     timestamptz,
    technician_sent_at timestamptz,
    send_failed_at     timestamptz,
    send_count         integer NOT NULL DEFAULT 0,
    -- The page or banner was shown in a browser. A strong hint, not proof.
    seen_at        timestamptz,
    response       text CHECK (response IN ('accepted', 'declined')),
    responded_at   timestamptz,
    preferred_days text NOT NULL DEFAULT '',
    response_note  text NOT NULL DEFAULT '',
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    CHECK ((response IS NULL) = (responded_at IS NULL))
);
CREATE INDEX service_notices_customer_idx ON service_notices (customer_id, created_at DESC);

-- The jobs a notice covers. due_id is the primary key, not half of one: an
-- occurrence is announced once, ever, and that is what makes the daily run safe
-- to repeat. "Send again" re-sends the same notice.
CREATE TABLE service_notice_items (
    due_id    uuid PRIMARY KEY REFERENCES service_maintenance_due(id) ON DELETE CASCADE,
    notice_id uuid NOT NULL REFERENCES service_notices(id) ON DELETE CASCADE
);
CREATE INDEX service_notice_items_notice_idx ON service_notice_items (notice_id);

-- Off until somebody turns it on. The module can run without ever writing to a
-- client, and a deploy must never be what starts it.
ALTER TABLE store_settings
    ADD COLUMN service_notices_enabled boolean NOT NULL DEFAULT false;

-- +goose Down

ALTER TABLE store_settings DROP COLUMN IF EXISTS service_notices_enabled;
DROP TABLE service_notice_items;
DROP TABLE service_notices;
DROP INDEX IF EXISTS equipment_technician_idx;
ALTER TABLE equipment
    DROP COLUMN IF EXISTS nameplate_photo_key,
    DROP COLUMN IF EXISTS technician_id;
DROP TABLE technicians;
