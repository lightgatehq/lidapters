### Release playbook (ship → Notion intel log → hand-curated website changelog)
When a change ships and is **served-reality-verified** (confirmed live via the key-auth API / orioncli — never record it before that):
1. **Append the facts to the Notion "Orion releases & update hooks" DB** — the append-only release intel store. Write for an external reader: what shipped + why it matters, real verifiable numbers, no inflation, no AI-attribution.
2. **The public changelog at `orionhq.run` is curated by hand from Notion** — it is not auto-published. Don't build a sync; a human consolidates Notion entries into site entries in the benefit-led voice.
