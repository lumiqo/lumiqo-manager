# Keep only dated stable releases from the pinned major. Unknown or malformed
# dates cannot establish that the seven-day waiting period has elapsed.
[
  .[]
  | select(.prerelease != true)
  | select(.version | test("^" + $major + "\\.[0-9]+\\.[0-9]+$"))
  | select(.created_at | type == "string")
  | . + {published: (try (
      .created_at
      | capture("^(?<whole>[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(?:\\.(?<fraction>[0-9]+))?Z$")
      | ((.whole + "Z" | fromdateiso8601) + ("0." + (.fraction // "0") | tonumber))
    ) catch null)}
  | select(.published != null and .published <= $cutoff)
]
| sort_by(.version | split(".") | map(tonumber))
| last
| .version // error("no dated stable release has passed the minimum release age")
