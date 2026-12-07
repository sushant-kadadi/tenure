// Dependency-free test (no gtest) so the target builds hermetically offline.
#include "targets/cpp/lru/lru.h"

#include <cstdio>
#include <cstdlib>
#include <string>

#define CHECK(cond)                                                   \
  do {                                                                \
    if (!(cond)) {                                                    \
      std::fprintf(stderr, "%s:%d CHECK failed: %s\n", __FILE__, __LINE__, #cond); \
      std::exit(1);                                                   \
    }                                                                 \
  } while (0)

int main() {
  tenure::LruCache<std::string, int> c(2);
  c.Put("a", 1);
  c.Put("b", 2);
  CHECK(c.Get("a").value() == 1);  // a is now most recent
  c.Put("c", 3);                   // evicts b
  CHECK(!c.Get("b").has_value());
  CHECK(c.Get("c").value() == 3);
  c.Put("a", 10);
  CHECK(c.Get("a").value() == 10);
  CHECK(c.Size() == 2);

  tenure::LruCache<int, int> zero(0);
  zero.Put(1, 1);
  CHECK(zero.Capacity() == 1 && zero.Size() == 1);
  std::puts("PASS");
  return 0;
}
