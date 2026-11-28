-- Other running processes use this revision to invalidate their state snapshots.
UPDATE control_revision SET revision = revision + 1 WHERE id = 1 AND (
    EXISTS (
        SELECT 1 FROM records
        WHERE kind = 'products' AND id = 'deadnodes'
          AND document->'agent_roles' IS DISTINCT FROM '{"orchestrator_skill":"rcp-orchestrator","worker_skill":"rcp-worker"}'::jsonb
    )
    OR EXISTS (
        SELECT 1 FROM records
        WHERE kind = 'product_agent_skills' AND product_id = 'deadnodes'
          AND document->>'name' IN ('deadnodes-orchestrator-role', 'deadnodes-worker-role')
    )
);

UPDATE records
SET document = jsonb_set(
    document,
    '{agent_roles}',
    '{"orchestrator_skill":"rcp-orchestrator","worker_skill":"rcp-worker"}'::jsonb,
    true
)
WHERE kind = 'products' AND id = 'deadnodes';

DELETE FROM records
WHERE kind = 'product_agent_skills'
  AND product_id = 'deadnodes'
  AND document->>'name' IN ('deadnodes-orchestrator-role', 'deadnodes-worker-role');
