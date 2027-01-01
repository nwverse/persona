//! Automatic avatar seed from straight (not premultiplied) sRGB RGBA8. The host owns decoding and cropping.

#![forbid(unsafe_code)]

/// One full-size still crop. Check this before borrowing a foreign slice or copying a JVM array.
pub const MAX_PIXELS: usize = 1024 * 1024;

pub fn valid_length(bytes: usize) -> bool {
    bytes != 0 && bytes <= MAX_PIXELS * 4 && bytes.is_multiple_of(4)
}

fn hue([r, g, b, a]: [u8; 4]) -> Option<usize> {
    if a <= 200 {
        return None;
    }
    let [r, g, b] = [r, g, b].map(i32::from);
    let max = r.max(g).max(b);
    let delta = max - r.min(g).min(b);
    if max < 90 || 10 * delta <= 3 * max {
        return None;
    }
    // Normalize before integer division: a negative red-sector numerator would truncate toward zero.
    let numerator = if max == r {
        (g - b).rem_euclid(6 * delta)
    } else if max == g {
        b - r + 2 * delta
    } else {
        r - g + 4 * delta
    };
    Some((6 * numerator / delta) as usize % 36)
}

/// The primary seed only, not the hub's subsequent palette and contrast adjustments.
pub fn seed(rgba: &[u8]) -> Result<[u8; 3], &'static str> {
    if !valid_length(rgba.len()) {
        return Err("look_colors: invalid RGBA byte length");
    }
    let (pixels, _) = rgba.as_chunks::<4>();
    let mut counts = [0u32; 36];
    for &pixel in pixels {
        if let Some(bin) = hue(pixel) {
            counts[bin] += 1;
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
        if hue(pixel).is_some_and(|bin| near.contains(&bin)) {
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
