-- Read by sqlc only (see sqlc.yaml), never executed. The schemas themselves
-- are created by deploy/postgres/init/03_grants_main_db.sh (AUTHORIZATION
-- main_owner); sqlc needs them declared before it parses the migrations.
CREATE SCHEMA auth;
CREATE SCHEMA business;
CREATE SCHEMA notifications;
CREATE SCHEMA network;
CREATE SCHEMA store;
CREATE SCHEMA catalog;
CREATE SCHEMA inventory;
CREATE SCHEMA commerce;
