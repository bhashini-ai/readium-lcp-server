CREATE TABLE content (
    id text PRIMARY KEY,
    encryption_key bytea NOT NULL,
    location text NOT NULL,
    length bigint NOT NULL CHECK (length >= 0),
    sha256 text NOT NULL,
    type text NOT NULL
);

CREATE TABLE license (
    id text PRIMARY KEY,
    user_id text NOT NULL,
    provider text NOT NULL,
    issued timestamptz NOT NULL,
    updated timestamptz,
    rights_print integer,
    rights_copy integer,
    rights_start timestamptz,
    rights_end timestamptz,
    content_fk text NOT NULL REFERENCES content(id),
    lsd_status integer NOT NULL DEFAULT 0,
    request_key bytea UNIQUE NOT NULL,
    request_hash bytea NOT NULL,
    revision bigint NOT NULL DEFAULT 0
);
CREATE INDEX license_content ON license(content_fk, issued DESC, id);
CREATE INDEX license_issued ON license(issued DESC, id);

-- Minimal notification fields only. No signed license, PIN or user key.
CREATE TABLE status_notification (
    license_id text PRIMARY KEY REFERENCES license(id),
    original_end timestamptz,
    retry_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX notification_due ON status_notification(retry_at);

CREATE TABLE applied_patch (
    license_id text NOT NULL REFERENCES license(id),
    operation text NOT NULL,
    rights_end timestamptz NOT NULL,
    PRIMARY KEY (license_id, operation)
);

CREATE TABLE readium_schema (service text PRIMARY KEY, version integer NOT NULL);
INSERT INTO readium_schema VALUES ('lcp', 1);
