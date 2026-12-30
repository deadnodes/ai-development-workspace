WITH ranked AS (
 SELECT id, row_number() OVER (PARTITION BY document->>'registered_repository_id', document->>'iid' ORDER BY julianday(document->>'provider_updated_at') DESC, julianday(document->>'updated_at') DESC, id DESC) AS n
 FROM records WHERE kind='merge_request_observations' AND coalesce(document->>'integration_id','')=''
)
DELETE FROM records WHERE kind='merge_request_observations' AND id IN (SELECT id FROM ranked WHERE n>1);
UPDATE records SET product_id='', document=json_set(json_remove(document,'$.product_id','$.integration_id'),'$.repository_id','')
 WHERE kind='merge_request_observations' AND coalesce(document->>'integration_id','')='';

WITH ranked AS (
 SELECT id, row_number() OVER (PARTITION BY document->>'registered_repository_id', document->>'branch', document->>'sha' ORDER BY julianday(document->>'updated_at') DESC, id DESC) AS n
 FROM records WHERE kind='base_commits'
)
DELETE FROM records WHERE kind='base_commits' AND id IN (SELECT id FROM ranked WHERE n>1);
UPDATE records SET product_id='', document=json_set(json_remove(document,'$.product_id'),'$.repository_id','') WHERE kind='base_commits';

WITH ranked AS (
 SELECT id, row_number() OVER (PARTITION BY document->>'registered_repository_id' ORDER BY julianday(document->>'since'), id) AS n
 FROM records WHERE kind='repository_history_syncs' AND document->>'kind'='merge_requests'
)
DELETE FROM records WHERE kind='repository_history_syncs' AND document->>'kind'='merge_requests' AND id IN (SELECT id FROM ranked WHERE n>1);
UPDATE records SET product_id='', document=json_set(json_remove(document,'$.product_id','$.repository_id','$.last_error','$.last_error_at','$.head_sha','$.target_sha','$.page','$.branch'),'$.repository_id','','$.cursor',document->>'since','$.backfill_done',json('false'))
 WHERE kind='repository_history_syncs' AND document->>'kind'='merge_requests';

WITH ranked AS (
 SELECT id, document,
  first_value(document->>'since') OVER (PARTITION BY document->>'registered_repository_id', document->>'branch' ORDER BY julianday(document->>'since'), id) AS earliest,
  count(*) OVER (PARTITION BY document->>'registered_repository_id', document->>'branch') AS group_size,
  row_number() OVER (PARTITION BY document->>'registered_repository_id', document->>'branch' ORDER BY julianday(document->>'last_success_at') DESC, id DESC) AS n
 FROM records WHERE kind='repository_history_syncs' AND document->>'kind'='base_commits'
)
UPDATE records SET product_id='', document=(SELECT json_set(
 json_set(
  CASE WHEN r.group_size>1 OR julianday(records.document->>'since')<>julianday(r.earliest)
   THEN json_set(json_remove(records.document,'$.product_id','$.last_error','$.last_error_at','$.head_sha','$.target_sha','$.page'),'$.cursor',r.earliest,'$.backfill_done',json('false'))
   ELSE json_remove(records.document,'$.product_id') END,
  '$.repository_id',''), '$.since',r.earliest)
 FROM ranked r WHERE r.id=records.id)
 WHERE kind='repository_history_syncs' AND document->>'kind'='base_commits' AND id IN (SELECT id FROM ranked WHERE n=1);
WITH ranked AS (
 SELECT id, row_number() OVER (PARTITION BY document->>'registered_repository_id', document->>'branch' ORDER BY julianday(document->>'last_success_at') DESC, id DESC) AS n
 FROM records WHERE kind='repository_history_syncs' AND document->>'kind'='base_commits'
)
DELETE FROM records WHERE kind='repository_history_syncs' AND document->>'kind'='base_commits' AND id IN (SELECT id FROM ranked WHERE n>1);

UPDATE records SET document=json_set(json_remove(document,'$.repository_id'),'$.registered_repository_id',coalesce(document->>'registered_repository_id',(SELECT r.document->>'registered_repository_id' FROM records r WHERE r.kind='repositories' AND r.id=records.document->>'repository_id' AND r.product_id=records.product_id),document->>'repository_id'))
 WHERE kind='history_links';
WITH ranked AS (
 SELECT id, row_number() OVER (PARTITION BY document->>'registered_repository_id', coalesce(document->>'merge_request',''), coalesce(document->>'commit','') ORDER BY (coalesce(document->>'feature_id','')<>'') DESC, julianday(document->>'updated_at') DESC, id DESC) AS n
 FROM records WHERE kind='history_links'
)
DELETE FROM records WHERE kind='history_links' AND id IN (SELECT id FROM ranked WHERE n>1);
