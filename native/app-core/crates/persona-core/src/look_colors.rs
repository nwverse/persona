//! Automatic avatar seed from straight (not premultiplied) sRGB RGBA8. The host owns decoding and cropping.

#![forbid(unsafe_code)]

/// One full-size still crop. Check this before borrowing a foreign slice or copying a JVM array.
pub const MAX_PIXELS: usize = 1024 * 1024;

pub fn valid_length(bytes: usize) -> bool {
    bytes != 0 && bytes <= MAX_PIXELS * 4 && bytes.is_multiple_of(4)
}

// Exact hue in units of one bin, in [0, 36). Keep the denominator so the
// neighborhood pass can compare with the two edges without another division.
fn hue([r, g, b, a]: [u8; 4]) -> Option<(i32, i32)> {
    if a <= 200 {
        return None;
    }
    let [r, g, b] = [r, g, b].map(i32::from);
    let max = r.max(g).max(b);
    let delta = max - r.min(g).min(b);
    if max < 90 || 10 * delta <= 3 * max {
        return None;
    }
    // The red-sector difference lies in [-delta, delta]. One turn always suffices.
    let numerator = if max == r {
        if g < b { g - b + 6 * delta } else { g - b }
    } else if max == g {
        b - r + 2 * delta
    } else {
        r - g + 4 * delta
    };
    Some((6 * numerator, delta))
}

/// The primary seed only, not the hub's subsequent palette and contrast adjustments.
pub fn seed(rgba: &[u8]) -> Result<[u8; 3], &'static str> {
    if !valid_length(rgba.len()) {
        return Err("look_colors: invalid RGBA byte length");
    }
    let (pixels, _) = rgba.as_chunks::<4>();
    let mut counts = [0u32; 36];
    for &pixel in pixels {
        if let Some((n, d)) = hue(pixel) {
            counts[(n as u32 / d as u32) as usize] += 1;
        }
    }
    if counts.iter().sum::<u32>() < 50 {
        return Ok([120; 3]);
    }
    let mut peak = 0;
    for bin in 1..36 {
        if counts[bin] > counts[peak] {
            peak = bin;
        }
    }

    // A second pass avoids keeping or sorting a copy of the crop. The peak itself is nonempty.
    let near = [(peak + 35) % 36, peak, (peak + 1) % 36];
    let middle = (near.iter().map(|&bin| counts[bin]).sum::<u32>() - 1) / 2;
    let mut channels = [[0u32; 256]; 3];
    for &pixel in pixels {
        if let Some((n, d)) = hue(pixel) {
            // Rotate the first selected bin to zero. Its three-bin interval is
            // half-open even when the original neighborhood straddled bin 35.
            let mut offset = n - near[0] as i32 * d;
            if offset < 0 {
                offset += 36 * d;
            }
            if offset >= 3 * d {
                continue;
            }
            for (histogram, value) in channels.iter_mut().zip(pixel) {
                histogram[value as usize] += 1;
            }
        }
    }
    Ok(channels.map(|histogram| {
        let mut seen = 0;
        for (value, count) in histogram.into_iter().enumerate() {
            seen += count;
            if seen > middle {
                return value as u8;
            }
        }
        unreachable!("each channel contains every pixel in the peak neighborhood")
    }))
}

/// Raw RGBA bytes in, a JSON string out. Invalid buffers are not gray pictures.
pub fn project_json(rgba: &[u8]) -> Result<String, &'static str> {
    let [r, g, b] = seed(rgba)?;
    Ok(format!("\"#{r:02X}{g:02X}{b:02X}\""))
}
