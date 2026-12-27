-- old-version-safe: Adds a trusted index operator extension and an unused function via a session-local helper; existing queries and stored text are unchanged.
-- Keep the extension dictionary fixed while the expression index exists; rebuild the index after rule changes.
CREATE EXTENSION IF NOT EXISTS btree_gin;

-- Resolve the extension once at install time, without changing the runtime function.
CREATE FUNCTION pg_temp.install_search_fold() RETURNS void
LANGUAGE plpgsql AS $migration$
DECLARE extension_schema name;
BEGIN
    SELECT n.nspname INTO STRICT extension_schema
    FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
    WHERE e.extname = 'unaccent';
    -- Normalizing long bodies is much costlier than a scalar comparison.
    -- Account for it so a skewed workspace does not favor a full body scan.
    EXECUTE format(
        'CREATE FUNCTION public.search_fold(text) RETURNS text LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE COST 1000 AS %L',
        format('SELECT %I.unaccent(%L::regdictionary, $1)', extension_schema, format('%I.unaccent', extension_schema))
    );
END
$migration$;

SELECT pg_temp.install_search_fold();
DROP FUNCTION pg_temp.install_search_fold();
