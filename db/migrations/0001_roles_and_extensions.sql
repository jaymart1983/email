-- migrate:up
CREATE EXTENSION IF NOT EXISTS pgcrypto;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'email_owner') THEN
        CREATE ROLE email_owner NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'email_app') THEN
        CREATE ROLE email_app NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'email_worker') THEN
        CREATE ROLE email_worker NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'email_explorer') THEN
        CREATE ROLE email_explorer NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'email_readonly') THEN
        CREATE ROLE email_readonly NOLOGIN;
    END IF;
END
$$;

CREATE SCHEMA IF NOT EXISTS auth AUTHORIZATION email_owner;
CREATE SCHEMA IF NOT EXISTS platform AUTHORIZATION email_owner;
CREATE SCHEMA IF NOT EXISTS core AUTHORIZATION email_owner;

REVOKE ALL ON SCHEMA auth FROM PUBLIC, email_explorer, email_readonly;
GRANT USAGE ON SCHEMA auth TO email_app;

REVOKE ALL ON SCHEMA platform FROM PUBLIC;
GRANT USAGE ON SCHEMA platform TO email_app, email_worker;

REVOKE ALL ON SCHEMA core FROM PUBLIC;
GRANT USAGE ON SCHEMA core TO email_app, email_worker, email_explorer, email_readonly;

-- migrate:down
DROP SCHEMA IF EXISTS core;
DROP SCHEMA IF EXISTS platform;
DROP SCHEMA IF EXISTS auth;
