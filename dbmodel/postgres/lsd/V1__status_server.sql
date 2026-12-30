CREATE TABLE license_status (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    status integer NOT NULL CHECK (status IN (1,2,4,8,16,32)),
    license_updated timestamptz NOT NULL,
    status_updated timestamptz NOT NULL,
    device_count integer NOT NULL CHECK (device_count >= 0),
    potential_rights_end timestamptz,
    license_ref text UNIQUE NOT NULL,
    rights_end timestamptz,
    original_issued timestamptz NOT NULL,
    original_end timestamptz,
    revision bigint NOT NULL DEFAULT 0
);
CREATE TABLE event (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    device_name text NOT NULL,
    timestamp timestamptz NOT NULL,
    type integer NOT NULL CHECK (type BETWEEN 1 AND 6),
    device_id text NOT NULL,
    license_status_fk bigint NOT NULL REFERENCES license_status(id)
);
CREATE INDEX event_history ON event(license_status_fk, id);
CREATE UNIQUE INDEX one_registration ON event(license_status_fk, device_id) WHERE type = 1;

-- A lost PATCH response must be reconciled before a different change can proceed.
CREATE TABLE rights_change (
    license_status_fk bigint NOT NULL REFERENCES license_status(id),
    operation text NOT NULL,
    request_hash bytea NOT NULL,
    event_type integer NOT NULL,
    target_status integer NOT NULL,
    device_id text NOT NULL,
    device_name text NOT NULL,
    retry_at timestamptz NOT NULL,
    target_end timestamptz NOT NULL,
    event_time timestamptz NOT NULL,
    completed boolean NOT NULL DEFAULT false,
    PRIMARY KEY (license_status_fk, operation)
);
CREATE UNIQUE INDEX one_pending ON rights_change(license_status_fk) WHERE NOT completed;

CREATE TABLE readium_schema (service text PRIMARY KEY, version integer NOT NULL);
INSERT INTO readium_schema VALUES ('lsd', 1);
