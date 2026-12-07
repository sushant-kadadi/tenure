# Add CRC-32C (Castagnoli) to the checksum crate
Scope: targets/rust

Add `pub fn crc32c(data: &[u8]) -> u32` using the reflected polynomial 0x82F63B78.
Test vector: crc32c(b"123456789") == 0xE3069283, crc32c(b"") == 0.
Share the bitwise loop with crc32 instead of duplicating it.
