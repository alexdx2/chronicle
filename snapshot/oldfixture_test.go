package snapshot

// oldFormatGraph is a version 2 graph.jsonl as written before extractor entries
// carried a blob: two extractor entries per file, one file-level blob.
const oldFormatGraph = `{"kind":"header","format":"chronicle-graph","version":2,"seq":7,"domains":["d"],"fact_schema":1,"counts":{"nodes":1,"coverage":2}}
{"kind":"node","id":"code:module:d:a","layer":"code","type":"module","domain":"d","name":"a","status":"active"}
{"kind":"coverage","path":"src/a.ts","blob":"1111111111111111111111111111111111111111","extractors":[{"id":"chronicle-scan","version":"fact-schema@1","status":"extracted"},{"id":"chronicle-structural","version":"fact-schema@1","status":"extracted"}]}
{"kind":"coverage","path":"src/b.ts","blob":"2222222222222222222222222222222222222222","extractors":[{"id":"chronicle-scan","version":"fact-schema@1","status":"skipped"}]}
`
