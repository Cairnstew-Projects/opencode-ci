---
name: docs
description: Update documentation to match a change
agent: build
---
## Task

Update the documentation for the supplied change. Match the existing structure
and tone; do not invent features.

## Constraints

- Only edit documentation files unless a code comment is wrong.
- Keep examples runnable.
- Do not reflow unrelated paragraphs.

## Output

Return:

1. The files changed and the sections updated.
2. Each documentation check you ran and its result, or `not run` with the
   reason.
3. Any documentation that is still missing.
