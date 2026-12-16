CREATE OR REPLACE FUNCTION rcp_retrieval_text(doc jsonb) RETURNS text
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
 SELECT concat_ws(E'\n', doc->>'title',doc->>'name',doc->>'description',doc->>'problem',doc->>'goal',doc->>'requirements',doc->>'constraints',doc->>'context',doc->>'objective',doc->>'rationale',doc->>'acceptance_criteria',doc->>'body',doc->>'reason',doc->>'current',doc->>'completed',doc->>'remaining',doc->>'next',doc->>'warnings',doc->>'resolution',doc->>'jira_keys')
$$;
