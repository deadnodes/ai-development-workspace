WITH ranked AS (
 SELECT id, row_number() OVER (PARTITION BY document->>'registered_repository_id', document->>'iid' ORDER BY (document->>'provider_updated_at')::timestamptz DESC NULLS LAST, (document->>'updated_at')::timestamptz DESC NULLS LAST, id DESC) AS n
 FROM records WHERE kind='merge_request_observations' AND coalesce(document->>'integration_id','')=''
)
DELETE FROM records r USING ranked x WHERE r.id=x.id AND x.n>1;
UPDATE records SET product_id='', document=jsonb_set(document-'product_id'-'integration_id','{repository_id}','""'::jsonb)
 WHERE kind='merge_request_observations' AND coalesce(document->>'integration_id','')='';

WITH ranked AS (
 SELECT id, row_number() OVER (PARTITION BY document->>'registered_repository_id', document->>'branch', document->>'sha' ORDER BY (document->>'updated_at')::timestamptz DESC NULLS LAST, id DESC) AS n
 FROM records WHERE kind='base_commits'
)
DELETE FROM records r USING ranked x WHERE r.id=x.id AND x.n>1;
UPDATE records SET product_id='', document=jsonb_set(document-'product_id','{repository_id}','""'::jsonb) WHERE kind='base_commits';

WITH ranked AS (
 SELECT id, row_number() OVER (PARTITION BY document->>'registered_repository_id' ORDER BY (document->>'since')::timestamptz, id) AS n
 FROM records WHERE kind='repository_history_syncs' AND document->>'kind'='merge_requests'
)
DELETE FROM records r USING ranked x WHERE r.id=x.id AND x.n>1;
UPDATE records SET product_id='',
 document=jsonb_set(jsonb_set(jsonb_set((document-'product_id'-'repository_id'-'last_error'-'last_error_at'-'head_sha'-'target_sha'-'page'-'branch'),'{repository_id}','""'::jsonb),'{cursor}',document->'since'),'{backfill_done}','false'::jsonb)
 WHERE kind='repository_history_syncs' AND document->>'kind'='merge_requests';

WITH ranked AS (
 SELECT id, document,
  first_value(document->'since') OVER (PARTITION BY document->>'registered_repository_id', document->>'branch' ORDER BY (document->>'since')::timestamptz, id) AS earliest,
  count(*) OVER (PARTITION BY document->>'registered_repository_id', document->>'branch') AS group_size,
  row_number() OVER (PARTITION BY document->>'registered_repository_id', document->>'branch' ORDER BY (document->>'last_success_at')::timestamptz DESC NULLS LAST, id DESC) AS n
 FROM records WHERE kind='repository_history_syncs' AND document->>'kind'='base_commits'
)
UPDATE records r SET product_id='', document=jsonb_set(
 jsonb_set(
  CASE WHEN x.group_size>1 OR (x.document->>'since')::timestamptz IS DISTINCT FROM (x.earliest #>> '{}')::timestamptz
   THEN jsonb_set(jsonb_set(x.document-'product_id'-'last_error'-'last_error_at'-'head_sha'-'target_sha'-'page','{cursor}',x.earliest),'{backfill_done}','false'::jsonb)
   ELSE x.document-'product_id' END,
  '{repository_id}','""'::jsonb),
 '{since}',x.earliest)
FROM ranked x WHERE r.id=x.id AND r.kind='repository_history_syncs' AND r.document->>'kind'='base_commits' AND x.n=1;
WITH ranked AS (
 SELECT id, row_number() OVER (PARTITION BY document->>'registered_repository_id', document->>'branch' ORDER BY (document->>'last_success_at')::timestamptz DESC NULLS LAST, id DESC) AS n
 FROM records WHERE kind='repository_history_syncs' AND document->>'kind'='base_commits'
)
DELETE FROM records r USING ranked x WHERE r.id=x.id AND x.n>1;

UPDATE records l SET document=jsonb_set(l.document-'repository_id','{registered_repository_id}',to_jsonb(coalesce(l.document->>'registered_repository_id',r.document->>'registered_repository_id',l.document->>'repository_id')))
 FROM records r WHERE l.kind='history_links' AND r.kind='repositories' AND r.id=l.document->>'repository_id' AND r.product_id=l.product_id;
UPDATE records SET document=jsonb_set(document-'repository_id','{registered_repository_id}',to_jsonb(coalesce(document->>'registered_repository_id',document->>'repository_id')))
 WHERE kind='history_links' AND coalesce(document->>'registered_repository_id','')='';
WITH ranked AS (
 SELECT id, row_number() OVER (PARTITION BY document->>'registered_repository_id', coalesce(document->>'merge_request',''), coalesce(document->>'commit','') ORDER BY (coalesce(document->>'feature_id','')<>'') DESC, (document->>'updated_at')::timestamptz DESC NULLS LAST, id DESC) AS n
 FROM records WHERE kind='history_links'
)
DELETE FROM records r USING ranked x WHERE r.id=x.id AND x.n>1;
