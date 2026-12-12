#!/bin/sh
# Schema and table-level grants inside chat_db.
#
#   chat_svc  SELECT/INSERT/UPDATE/DELETE on schema chat only; cannot
#             CREATE, ALTER or DROP anything.
set -eu

psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname chat_db <<'SQL'
REVOKE ALL ON SCHEMA public FROM PUBLIC;
ALTER  SCHEMA public OWNER TO chat_owner;

CREATE SCHEMA chat AUTHORIZATION chat_owner;
GRANT USAGE ON SCHEMA chat TO chat_svc;

-- Tables and sequences (messages.id is BIGSERIAL) that future migrations
-- create as chat_owner are granted automatically.
ALTER DEFAULT PRIVILEGES FOR ROLE chat_owner IN SCHEMA chat
  GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO chat_svc;
ALTER DEFAULT PRIVILEGES FOR ROLE chat_owner IN SCHEMA chat
  GRANT USAGE, SELECT ON SEQUENCES TO chat_svc;
SQL
