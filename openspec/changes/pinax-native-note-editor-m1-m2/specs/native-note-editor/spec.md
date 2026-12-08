## ADDED Requirements

### Requirement: Read fixed document data without mutation

Pinax SHALL serve document statistics, normalized heading positions, visible relation counts and deterministic search filters under supervised reader scopes.

#### Scenario: Open a note and inspect its information

- **WHEN** an authorized reader opens a fixed revision and reads its metadata and links
- **THEN** the file contents, mtime, updated_at and revision remain identical and document and metadata statistics agree

#### Scenario: Select editor node semantics

- **WHEN** a reader explicitly requests editor nodes
- **THEN** math and code metadata are projected as inert text and pagination stays bound to that profile

#### Scenario: Combine deterministic search filters

- **WHEN** the query combines keywords, tag, location, date, word count, feature or task filters
- **THEN** the reader applies the intersection locally and paginates in a stable order

### Requirement: Supervised version-bound editor save

Pinax SHALL bind an editor proposal to object_id, expected_revision and idempotency_key, require confirmation before apply and preserve a proof receipt for replay.

#### Scenario: Content changes after preview

- **WHEN** the authorized object has drifted at apply
- **THEN** the service returns a conflict with its current revision and preserves the competing content

#### Scenario: Confirm and replay a proposal

- **WHEN** the same session applies and explicitly replays the exact confirmed proposal
- **THEN** a successful operation has one saved change, a pre-write snapshot, record evidence and the resulting revision
