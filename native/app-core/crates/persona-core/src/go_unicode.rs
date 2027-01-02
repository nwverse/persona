//! Go's Unicode 17.0 L* and Nd additions to the locked Unicode 16 category table.
//! `is_alphabetic` would count marks and letter numbers too.

use unicode_general_category::{GeneralCategory, get_general_category};

pub(super) fn digit(c: char) -> bool {
    matches!(c as u32, 0x11de0..=0x11de9) || get_general_category(c) == GeneralCategory::DecimalNumber
}

pub(super) fn letter(c: char) -> bool {
    matches!(c as u32,
        0x088f | 0x0c5c | 0x0cdc | 0xa7ce..=0xa7cf | 0xa7d2 | 0xa7d4 | 0xa7f1 |
        0x10940..=0x10959 | 0x10ec5..=0x10ec7 | 0x11db0..=0x11ddb |
        0x16ea0..=0x16eb8 | 0x16ebb..=0x16ed3 | 0x16ff2..=0x16ff3 |
        0x187f8..=0x187ff | 0x18d09..=0x18d1e | 0x18d80..=0x18df2 |
        0x1e6c0..=0x1e6de | 0x1e6e0..=0x1e6e2 | 0x1e6e4..=0x1e6e5 | 0x1e6e7..=0x1e6ed |
        0x1e6f0..=0x1e6f4 | 0x1e6fe..=0x1e6ff | 0x2b73a..=0x2b73f | 0x2cea2..=0x2cead | 0x323b0..=0x33479)
        || get_general_category(c).abbreviation().starts_with('L')
}
