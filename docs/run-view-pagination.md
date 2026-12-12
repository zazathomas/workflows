# Run-view pagination

The fork's `/api/v1/extensions/run-view?view=summary` endpoint returns a compact projection of the live workflows: identity, phase, timestamps and the workflow-template, cluster-workflow-template and cron-workflow labels.
It reads the server's reflected live store only.
Archived workflows are not part of a run-view page.

## Cursors are opaque and bound to the request

The old endpoint treated `continue` as a numeric offset.
It now returns a versioned, opaque token in `metadata.continue` and accepts that token back in `continue`.
The token is base64url-encoded JSON with a checksum, not an offset, so clients must treat it as a string they store and resend unchanged.
Decode, validation and scope checks happen server-side.

A cursor is bound to the normalized view and namespace that issued it.
A token from one namespace is rejected with `400 Bad Request` in another namespace, and a token from another view is rejected as well.
Malformed, truncated, oversized, tampered or unknown-version tokens also return `400 Bad Request`.
The server never echoes the rejected token.

Authorization is unchanged: every page, including a continuation, checks `list workflows` with the caller's credentials in the requested namespace before reading the store.
A continuation does not retain or widen the permissions of the request that issued it.

## Ordering and page size

A page is ordered by `startedat` descending, then by workflow UID descending.
Both keys are stored in the live SQLite projection, and a run whose `startedat` is missing sorts after every run that has a start time.
The fixed-width UTC timestamp stored in the `startedat` column makes SQLite's text order chronological.
The page size remains 160.
The store reads one extra row to decide whether another page exists, so a page does not run a `COUNT` query and does not change the upstream totals or list contracts.

## Missing start times

A workflow that has not started has an empty `startedat` value.
Those runs tie with each other, so the UID decides their order.
They always follow runs that have started, even when their UID would sort earlier.

## Inserts and moving sort keys

Keyset pagination follows sort keys, it does not snapshot the first page's result set.

- A workflow inserted ahead of the cursor (a newer `startedat`) is not returned by the next page, because the client has already passed that position.
  Reload the view from the first page to see it.
- A workflow inserted behind the cursor (an older `startedat`, or a newly started workflow whose time is before the cursor) is returned by a later page.
- A workflow whose `startedat` changes between pages moves in the order.
  If it moves behind the cursor it can appear twice across pages; the dashboard merges pages by UID, so it displays once.
  If it moves ahead of the cursor it can be skipped.
- A deleted workflow does not disrupt the order: the cursor position is the sort key, not a row identity that must still exist.

Clients that need a stable snapshot should read all pages without changing filters and deduplicate by UID, as the dashboard does.

## Projection and JSON decoding

A run-view page selects scalar columns and the three exposed labels.
It never selects or decodes the stored workflow JSON, so a row whose JSON is unreadable still contributes its summary columns.
The projection still omits specs, parameters, node status and annotations.
A store without a keyset pager falls back to sorting its live list in memory and applying the same cursor, but the SQLite store always uses the keyset query.

## Limits

The endpoint keeps its existing authorization, instance filtering, live-only scope, eight-second request timeout and 64 concurrent request slots.
A page does not hydrate offloaded node status or count archived workflows.
