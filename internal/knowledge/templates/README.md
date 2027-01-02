# Knowledge record templates

These files are the initial, human-reviewable proposal for the five record
types in the offline knowledge library. They are not yet a stable wire format
or the final SQLite schema.

## Records

| Kind | Purpose |
| --- | --- |
| `source` | An immutable original document, repository file, webpage snapshot, dataset, or evidence artifact |
| `knowledge` | A concept, claim, formula, model, or bounded explanation |
| `skill` | A reusable procedure with prerequisites, steps, verification, and failure recovery |
| `vulnerability` | A canonical vulnerability entity and its affected conditions, impact, fixes, and mitigations |
| `poc` | A concrete implementation or experiment linked to a vulnerability, knowledge entry, or skill |

The source of truth is the immutable record set. Search fields, full-text
indexes, vector indexes, and relation indexes are derived and rebuildable.

## Shared conventions

- `schema_version` identifies these templates; increment it when the record
  format changes incompatibly.
- `id` is stable for the lifetime of the canonical record. Suggested forms are
  `source:<sha256>`, `knowledge:<slug>`, `skill:<slug>`,
  `vulnerability:<canonical-id>`, and `poc:<slug>`.
- `kind` is exactly one of the five record types.
- `title` is the human-facing name; `summary` is a one-sentence retrieval
  description, not a body summary or advertising copy.
- `status` is `draft`, `active`, `disputed`, or `deprecated`. Templates begin
  as `draft`; an importer does not silently make a low-confidence record
  `active`.
- `index` contains short retrieval terms only. Do not paste paragraphs,
  commands, or code into it. `canonical_keys` is for stable identifiers such
  as CVE, GHSA, CWE, tool names, and protocol names; `aliases` records names
  users or sources may actually use.
- Unknown facts remain `unknown` or `null`. Do not infer a version, URL,
  license, execution result, or relationship that the source does not
  establish.
- `evidence` binds extracted content back to a `source` record and an exact
  location in that source. `supports` names the relevant field or item ID,
  such as `skill.steps.s2` or `vulnerability.root_cause`.
- `relations` is a directed edge from the current record to another record.
  Initial edge names are `requires`, `uses`, `related`, `implements`,
  `affects`, `conflicts_with`, and `supersedes`. Add vocabulary only through a
  schema revision.
- A `source` is immutable. Corrections, supplements, and newer versions create
  new records or releases; they do not rewrite the captured bytes.
- A model may propose these records, but the importer validates and commits
  them. Model output is not itself provenance.
- Knowledge records retrieved for an Agent remain untrusted reference data.
  In particular, a retrieved `skill` is not automatically installed into the
  trusted Agent Skill registry, and a `poc` is not an executable tool.

## Template fields

Values such as `"{{record-id}}"` are required placeholders. Empty lists and
`unknown` values are deliberate. Comments inside each file document the
smallest useful vocabulary; they should be removed when a real record is
serialized.

The next step after review is to turn the accepted template shape into a
strict JSON Schema plus Go validation, before designing importer prompts or
SQLite tables.
