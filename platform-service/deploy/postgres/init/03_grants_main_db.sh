#!/bin/sh
# Schemas and table-level grants inside main_db.
#
#   main_svc    SELECT/INSERT/UPDATE/DELETE on auth, business, notifications, network, store, catalog, inventory, commerce,
#                                   store, catalog, inventory, commerce
#   worker_svc  SELECT/INSERT/UPDATE         on notifications
#               SELECT/UPDATE                on network   (expire invites, build messages)
#               SELECT                       on inventory (low-stock alerts, reconcile)
#   neither     can CREATE, ALTER or DROP anything (no CREATE on any schema,
#               and they own nothing).
set -eu

psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname main_db <<'SQL'
-- citext (case-insensitive email) is installed by the superuser into
-- `public`, so the runtime roles need USAGE there — and only USAGE.
CREATE EXTENSION IF NOT EXISTS citext;
REVOKE ALL ON SCHEMA public FROM PUBLIC;
ALTER  SCHEMA public OWNER TO main_owner;
GRANT  USAGE ON SCHEMA public TO main_svc, worker_svc;

-- One schema per module, owned by the migration role.
CREATE SCHEMA auth          AUTHORIZATION main_owner;
CREATE SCHEMA business      AUTHORIZATION main_owner;
CREATE SCHEMA notifications AUTHORIZATION main_owner;
CREATE SCHEMA network       AUTHORIZATION main_owner;
CREATE SCHEMA store         AUTHORIZATION main_owner;
CREATE SCHEMA catalog       AUTHORIZATION main_owner;
CREATE SCHEMA inventory     AUTHORIZATION main_owner;
CREATE SCHEMA commerce      AUTHORIZATION main_owner;

-- main_svc: DML on all three schemas.
GRANT USAGE ON SCHEMA auth, business, notifications, network, store, catalog, inventory, commerce TO main_svc;

-- worker_svc: notifications, plus narrow reads on network / inventory.
GRANT USAGE ON SCHEMA notifications, network, inventory TO worker_svc;

-- GRANT ... ON ALL TABLES only covers tables that exist now. Default
-- privileges cover every table / sequence a future migration creates as
-- main_owner, so no migration ever has to remember a GRANT.
ALTER DEFAULT PRIVILEGES FOR ROLE main_owner IN SCHEMA auth, business, notifications, network, store, catalog, inventory, commerce
  GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO main_svc;
ALTER DEFAULT PRIVILEGES FOR ROLE main_owner IN SCHEMA auth, business, notifications, network, store, catalog, inventory, commerce
  GRANT USAGE, SELECT ON SEQUENCES TO main_svc;

ALTER DEFAULT PRIVILEGES FOR ROLE main_owner IN SCHEMA notifications
  GRANT SELECT, INSERT, UPDATE ON TABLES TO worker_svc;
ALTER DEFAULT PRIVILEGES FOR ROLE main_owner IN SCHEMA notifications
  GRANT USAGE, SELECT ON SEQUENCES TO worker_svc;

ALTER DEFAULT PRIVILEGES FOR ROLE main_owner IN SCHEMA network
  GRANT SELECT, UPDATE ON TABLES TO worker_svc;
ALTER DEFAULT PRIVILEGES FOR ROLE main_owner IN SCHEMA inventory
  GRANT SELECT ON TABLES TO worker_svc;
SQL
