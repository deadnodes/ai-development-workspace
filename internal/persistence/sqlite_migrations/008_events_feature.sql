-- A moved Feature keeps its old events, so its history is read by the Feature alone.
CREATE INDEX IF NOT EXISTS events_feature_sequence ON events(feature_id,sequence DESC);
