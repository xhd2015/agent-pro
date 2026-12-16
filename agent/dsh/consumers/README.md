# Incremental session consumers

`Bus.Sync` resumes from the last committed frame boundary and reads complete
batches within its per-call budget. The default consumers store small JSON
records under `Options.Dir` or the configured home.

An index-backed caller sets `Options.Projection` and `Options.SessionDir`.
The bus resolves the directory from the current artifact, reads the persisted
checkpoint and applies each batch through the projection. The projection
commits its own indexes and the supplied checkpoint in one transaction. When
the artifact changes, a reset batch replaces both together. For this mode,
the bus uses a fixed set of synchronization locks and loads checkpoints from
the projection storage on demand.
