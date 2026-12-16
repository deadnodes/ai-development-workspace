DROP VIEW retrieval_source;
CREATE VIEW retrieval_source AS
 SELECT id,kind,CASE WHEN kind='products' THEN id ELSE coalesce(product_id,'') END AS product_id,
 coalesce(feature_id,'') AS feature_id,coalesce(document->>'title',document->>'name',document->>'kind','') AS title,
 concat_ws(char(10),document->>'title',document->>'name',document->>'description',document->>'problem',document->>'goal',document->>'requirements',document->>'constraints',document->>'context',document->>'objective',document->>'rationale',document->>'acceptance_criteria',document->>'body',document->>'reason',document->>'current',document->>'completed',document->>'remaining',document->>'next',document->>'warnings',document->>'resolution',document->>'jira_keys') AS body,coalesce(document->>'status','') AS recorded_status
 FROM records WHERE kind IN ('products','features','integrations','memories','repositories');
