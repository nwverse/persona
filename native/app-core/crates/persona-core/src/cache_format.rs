//! Versioned cache envelope. The payload is the boundary's bincode, not another serialization of its JSON.

const MAGIC: &[u8; 8] = b"PCACHE01";
pub const HEADER_LEN: usize = MAGIC.len() + 1 + 4;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
#[repr(u8)]
pub enum Kind {
    Launch = 1,
    Chat = 2,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Fault {
    Truncated,
    Magic,
    Kind,
    Checksum,
}

/// Reflected CRC-32/ISO-HDLC. Table n advances one byte followed by n zero bytes.
static TABLES: [[u32; 256]; 8] = {
    let mut tables = [[0; 256]; 8];
    let mut i = 0;
    while i < 256 {
        let mut value = i as u32;
        let mut bit = 0;
        while bit < 8 {
            value = (value >> 1) ^ if value & 1 != 0 { 0xedb8_8320 } else { 0 };
            bit += 1;
        }
        tables[0][i] = value;
        i += 1;
    }
    let mut n = 1;
    while n < tables.len() {
        let mut i = 0;
        while i < 256 {
            let prev = tables[n - 1][i];
            tables[n][i] = tables[0][prev as u8 as usize] ^ (prev >> 8);
            i += 1;
        }
        n += 1;
    }
    tables
};

fn crc32(bytes: &[u8]) -> u32 {
    let mut crc = u32::MAX;
    let (blocks, tail) = bytes.as_chunks::<8>();
    for &[a, b, c, d, e, f, g, h] in blocks {
        // Only the low four bytes depend on the preceding block. No alignment or host endian assumption.
        let [a, b, c, d] = (crc ^ u32::from_le_bytes([a, b, c, d])).to_le_bytes();
        crc = TABLES[7][a as usize]
            ^ TABLES[6][b as usize]
            ^ TABLES[5][c as usize]
            ^ TABLES[4][d as usize]
            ^ TABLES[3][e as usize]
            ^ TABLES[2][f as usize]
            ^ TABLES[1][g as usize]
            ^ TABLES[0][h as usize];
    }
    for &byte in tail {
        crc = TABLES[0][usize::from(crc as u8 ^ byte)] ^ (crc >> 8);
    }
    !crc
}

/// Write this header followed by `payload`. Keeping them separate avoids a second copy of a multi-MiB tail.
pub fn encode_header(kind: Kind, payload: &[u8]) -> [u8; HEADER_LEN] {
    let mut header = [0; HEADER_LEN];
    header[..8].copy_from_slice(MAGIC);
    header[8] = kind as u8;
    header[9..].copy_from_slice(&crc32(payload).to_le_bytes());
    header
}

pub fn decode(kind: Kind, bytes: &[u8]) -> Result<&[u8], Fault> {
    let (header, payload) = bytes.split_at_checked(HEADER_LEN).ok_or(Fault::Truncated)?;
    if &header[..8] != MAGIC {
        return Err(Fault::Magic);
    }
    if header[8] != kind as u8 {
        return Err(Fault::Kind);
    }
    if header[9..] != crc32(payload).to_le_bytes() {
        return Err(Fault::Checksum);
    }
    Ok(payload)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn known_crc_and_header_layout() {
        assert_eq!(
            &encode_header(Kind::Chat, b"123456789"),
            b"PCACHE01\x02\x26\x39\xf4\xcb"
        );
        assert_eq!(&encode_header(Kind::Launch, &[]), b"PCACHE01\x01\0\0\0\0");
    }

    #[test]
    fn sliced_crc_matches_a_bit_at_a_time_at_all_alignments() {
        let mut state = 1_u32;
        let data: Vec<_> = (0..65_544)
            .map(|_| {
                state = state.wrapping_mul(1_664_525).wrapping_add(1_013_904_223);
                (state >> 24) as u8
            })
            .collect();
        for offset in 0..8 {
            // Independent MSB-first polynomial, reflecting the input and final register.
            let mut register = u32::MAX;
            for (i, byte) in data[offset..].iter().enumerate() {
                register ^= u32::from(byte.reverse_bits()) << 24;
                for _ in 0..8 {
                    register = (register << 1) ^ if register >> 31 == 1 { 0x04c1_1db7 } else { 0 };
                }
                if !(512..65_528).contains(&i) {
                    let input = &data[offset..=offset + i];
                    assert_eq!(crc32(input), !register.reverse_bits(), "offset {offset}, end {i}");
                }
            }
        }
    }

    #[test]
    fn every_truncation_and_single_bit_change_is_detected() {
        for len in 0..=40 {
            let payload: Vec<u8> = (0..len).map(|i| (i as u8).wrapping_mul(97)).collect();
            let mut bytes = [encode_header(Kind::Launch, &payload).as_slice(), &payload].concat();
            assert_eq!(decode(Kind::Launch, &bytes), Ok(payload.as_slice()));
            assert_eq!(decode(Kind::Chat, &bytes), Err(Fault::Kind));
            for end in 0..bytes.len() {
                assert!(decode(Kind::Launch, &bytes[..end]).is_err());
                for bit in 0..8 {
                    bytes[end] ^= 1 << bit;
                    assert!(decode(Kind::Launch, &bytes).is_err());
                    bytes[end] ^= 1 << bit;
                }
            }
        }
    }
}
