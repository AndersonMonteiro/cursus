CREATE TABLE audit.entries (
    seq           bigint      PRIMARY KEY,
    chain_version integer     NOT NULL,
    occurred_at   timestamptz NOT NULL,
    tenant        text        NOT NULL,
    actor         text        NOT NULL,
    action        text        NOT NULL,
    refs          jsonb       NOT NULL,
    digests       jsonb       NOT NULL,
    prev_hash     text        NOT NULL UNIQUE,
    hash          text        NOT NULL UNIQUE
);

-- The role is created by the environment, which holds its password; see
-- ADR-0005. It is granted no UPDATE, DELETE, or TRUNCATE.
GRANT USAGE ON SCHEMA audit TO cursus_app;
GRANT SELECT, INSERT ON audit.entries TO cursus_app;
