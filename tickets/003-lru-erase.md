# Add Erase and Contains to LruCache
Scope: targets/cpp

`targets/cpp/lru/lru.h`: add `bool Erase(const K&)` (returns whether a key was removed) and
`bool Contains(const K&) const` (must NOT change recency). Extend lru_test.cc to cover both,
including that Contains does not affect eviction order.
