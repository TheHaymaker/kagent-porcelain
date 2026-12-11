-- Workbench database provisioning, run once by a database administrator
-- alongside kagent's own provisioning, before the first install.
--
-- Workbench shares kagent's database and its two logins. kagent's owner role
-- applies Workbench's migrations (they run as kagent "ExtraMigrations"), and
-- kagent's read/write role serves Workbench's queries. Replace the role names
-- if you changed config.database.owner.role / readWrite.role.

CREATE SCHEMA IF NOT EXISTS workbench AUTHORIZATION kagent_owner;

-- Lessons embed text with pgvector (ADR 0011). Installing an extension needs
-- an administrator, so it is done here, before the server's migrations run:
-- the migration uses pgvector in whichever schema it was installed in, and
-- would otherwise try to install it in public as the owner, which fails.
-- If kagent's own provisioning installed it (in its vector schema,
-- "extensions" by default), this changes nothing. The server must have the
-- package: kagent's bundled PostgreSQL needs a pgvector image (deploy/gcp/up.sh
-- sets one); Cloud SQL for PostgreSQL ships pgvector, with no database flag,
-- and CREATE EXTENSION works for cloudsqlsuperuser members.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'vector') THEN
        IF NOT EXISTS (SELECT 1 FROM pg_available_extensions WHERE name = 'vector') THEN
            RAISE EXCEPTION 'pgvector is not installed on this server; lessons need it (ADR 0011). Use a PostgreSQL image or service with pgvector.';
        END IF;
        CREATE SCHEMA IF NOT EXISTS extensions;
        CREATE EXTENSION vector WITH SCHEMA extensions;
    END IF;
END
$$;
DO $$
DECLARE
    s text;
BEGIN
    SELECT n.nspname INTO s FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
        WHERE e.extname = 'vector';
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO kagent_owner, kagent_readwrite', s);
END
$$;
GRANT USAGE ON SCHEMA workbench TO kagent_readwrite;

-- Tables the owner creates from now on are readable and writable by the
-- read/write role...
ALTER DEFAULT PRIVILEGES FOR ROLE kagent_owner IN SCHEMA workbench
    GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO kagent_readwrite;
ALTER DEFAULT PRIVILEGES FOR ROLE kagent_owner IN SCHEMA workbench
    GRANT USAGE, SELECT ON SEQUENCES TO kagent_readwrite;

-- ...except the audit trail, which the application may only append to. A
-- trigger refuses UPDATE and DELETE as well; this makes the refusal a
-- privilege and not only a trigger the owner could drop.
-- Run this part after the first migration has created the table:
--   REVOKE UPDATE, DELETE, TRUNCATE ON workbench.audit_event FROM kagent_readwrite;
