//! Real wire bytes and independently authored expectations, not a codec-generated corpus.

use persona_core::{screen_link::project_json as link, screen_video::project_json as video};
use serde_json::{Value, json};
use std::collections::HashSet;

const LINK: &str = include_str!("../../../../../spec/fixtures/screen-link/messages.json");
const VIDEO: &str = include_str!("../../../../../spec/fixtures/screen-video/messages.json");
type Codec = fn(&str) -> Result<String, &'static str>;

fn project(codec: Codec, input: &Value) -> Value {
    serde_json::from_str(&codec(&input.to_string()).unwrap()).unwrap()
}

fn frame(code: u8, body: &[u8]) -> Value {
    use std::fmt::Write;
    let mut hex = format!("{:08x}{code:02x}", body.len() + 1);
    for byte in body {
        write!(hex, "{byte:02x}").unwrap();
    }
    json!({"frame_hex":hex})
}

#[test]
fn shared_frames_in_both_directions() {
    let manifest: Value = serde_json::from_str(include_str!("../../../tests/approval_screen_manifest.json")).unwrap();
    for (kind, raw, count, exact_count, codec) in [
        ("screen_link", LINK, 17, 14, link as Codec),
        ("screen_video", VIDEO, 20, 8, video),
    ] {
        let doc: Value = serde_json::from_str(raw).unwrap();
        assert_eq!(doc["version"], 1);
        let cases = doc["cases"].as_array().unwrap();
        let names: Vec<_> = cases.iter().map(|c| c["name"].as_str().unwrap()).collect();
        assert_eq!(names.len(), count);
        assert_eq!(names.iter().collect::<HashSet<_>>().len(), count);
        assert_eq!(manifest[kind], json!(names));
        assert_eq!(cases.iter().filter(|c| c["exact"] == true).count(), exact_count);
        for row in cases {
            let input = &row["input"];
            let want = &row["expected"];
            assert_eq!(project(codec, input), *want, "{}", row["name"]);
            let mut message = want.clone();
            if kind == "screen_link" && message["type"] == "unknown" {
                message["body_hex"] = json!(&input["frame_hex"].as_str().unwrap()[10..]);
            }
            let encoded = project(codec, &json!({"encode": message}));
            if row["exact"].as_bool().unwrap() {
                assert_eq!(encoded, *input, "{}", row["name"]);
            }
            assert_eq!(project(codec, &encoded), *want, "{}", row["name"]);
            assert!(codec(&row.to_string()).is_err());
            let hex = input["frame_hex"].as_str().unwrap();
            for end in (0..hex.len()).step_by(2) {
                assert!(codec(&json!({"frame_hex": &hex[..end]}).to_string()).is_err());
            }
            assert!(codec(&json!({"frame_hex":format!("{hex}00")}).to_string()).is_err());
        }
    }
}

#[test]
fn every_code_and_full_width_integers() {
    for code in 0..=255u8 {
        let raw = frame(code, &[0, code, 0xff]);
        let body = format!("00{code:02x}ff");
        let mut unknown = json!({"type":"unknown", "code":code, "body_hex":body});
        let encode = json!({"encode":unknown});
        if !matches!(code, 1..=8 | 16..=19) {
            assert_eq!(project(video, &raw), unknown);
            assert_eq!(project(video, &encode), raw);
        } else {
            assert!(video(&encode.to_string()).is_err());
        }
        if !matches!(code, 1..=11 | 14) {
            unknown.as_object_mut().unwrap().remove("body_hex");
            assert_eq!(project(link, &raw), unknown);
            assert_eq!(project(link, &encode), raw);
        } else {
            assert!(link(&encode.to_string()).is_err());
        }
    }
    for n in [0, 1, (1 << 53) - 1, 1 << 53, (1 << 53) + 1, 1 << 63, u64::MAX] {
        let mut report = u32::MAX.to_be_bytes().to_vec();
        report.extend(n.to_be_bytes());
        report.extend((!n).to_be_bytes());
        report.extend(1u32.to_be_bytes());
        report.push(255);
        for (codec, input, expected) in [
            (
                link as Codec,
                frame(6, &n.to_be_bytes()),
                json!({"type":"ping","value":n}),
            ),
            (
                video,
                frame(17, &report),
                json!({"type":"report","last_frame":u32::MAX,"capture_micros":n,
                "arrival_micros":!n,"bytes_since_last":1,"flags":255}),
            ),
        ] {
            assert_eq!(project(codec, &input), expected);
            assert_eq!(project(codec, &json!({"encode":expected})), input);
        }
    }
}

#[test]
fn sizes_are_checked_before_narrowing() {
    for (codec, max) in [(link as Codec, 1 << 20), (video, 4 << 20)] {
        let input = json!({"frame_hex":format!("{max:08x}fe{}", "ff".repeat(max-1))});
        let message = json!({"type":"unknown", "code":254, "body_hex":"ff".repeat(max-1)});
        assert!(project(codec, &input)["type"] == "unknown");
        assert!(project(codec, &json!({"encode":message})) == input);
        let beyond = max + 1;
        assert!(codec(&json!({"frame_hex":format!("{beyond:08x}fe{}", "ff".repeat(max))}).to_string()).is_err());
        assert!(
            codec(&json!({"encode":{"type":"unknown","code":254,"body_hex":"ff".repeat(max)}}).to_string()).is_err()
        );
    }
    for (count, len, valid) in [
        (0, 0, true),
        (255, 0, true),
        (256, 0, false),
        (1, 65535, true),
        (1, 65536, false),
    ] {
        let msg = json!({"type":"format","parameter_sets_hex":vec!["00".repeat(len);count]});
        let encoded = video(&json!({"encode":msg}).to_string());
        assert_eq!(encoded.is_ok(), valid);
        if let Ok(encoded) = encoded {
            assert_eq!(
                video(&encoded).map(|s| serde_json::from_str::<Value>(&s).unwrap()),
                Ok(msg)
            );
        }
    }
}

#[test]
fn borrowed_blobs_cross_hex_chunks_without_padding_or_stale_bytes() {
    for n in [0usize, 1, 2, 255, 256, 257, 511, 512, 513, 4097] {
        let payload: Vec<_> = (0..n).map(|i| i as u8).collect();
        let hex: String = payload.iter().map(|b| format!("{b:02x}")).collect();
        for (codec, code, prefix, key) in [
            (link as Codec, 1, 9, "bytes_hex"),
            (video, 3, 13, "sample_hex"),
            (video, 200, 0, "body_hex"),
        ] {
            let mut body = vec![255; prefix];
            body.extend_from_slice(&payload);
            let original = frame(code, &body);
            let raw = original["frame_hex"].as_str().unwrap().to_ascii_uppercase();
            let decoded = project(codec, &json!({"frame_hex":raw}));
            assert_eq!(decoded[key], hex);
            assert_eq!(project(codec, &json!({"encode":decoded})), original);
            for bad in [
                format!("{raw}0"),
                format!("{}G", &raw[..raw.len() - 1]),
                format!("é{}", &raw[2..]),
            ] {
                assert!(codec(&json!({"frame_hex":bad}).to_string()).is_err());
            }
        }
        let sets = json!({"type":"format","parameter_sets_hex":["",hex,"ff",hex]});
        let encoded = project(video, &json!({"encode":sets}));
        assert_eq!(project(video, &encoded), sets);
    }
}

#[test]
fn invalid_headers_bodies_and_envelopes_fail_closed() {
    for codec in [link as Codec, video] {
        for bad in [
            "",
            "not JSON",
            "null",
            "[]",
            "{}",
            r#"{"frame_hex":null}"#,
            r#"{"encode":[]}"#,
            r#"{"frame_hex":"00000001fe","frame_hex":"00000001fe"}"#,
            r#"{"frame_hex":"00000001fe","expected":{}}"#,
            r#"{"encode":{"type":"unknown","code":256,"body_hex":""}}"#,
            r#"{"encode":{"type":"unknown","code":200,"code":201,"body_hex":""}}"#,
            r#"{"encode":{"type":"unknown","code":200,"body_hex":"fg"}}"#,
        ] {
            assert!(codec(bad).is_err(), "accepted {bad}");
        }
        for hex in [
            "",
            "0",
            "00000000",
            "00000000fe",
            "00000002ff",
            "ffffffff01",
            "00000001fe0",
            "00000001+1",
            "00000001é",
        ] {
            assert!(codec(&json!({"frame_hex":hex}).to_string()).is_err());
        }
    }
    for number in ["-1", "1.5", "18446744073709551616", "null", "true", "\"1\""] {
        let bad = format!(r#"{{"encode":{{"type":"ping","value":{number}}}}}"#);
        assert!(link(&bad).is_err());
        let bad = format!(
            r#"{{"encode":{{"type":"frame","number":0,"capture_micros":{number},"flags":0,"sample_hex":""}}}}"#
        );
        assert!(video(&bad).is_err());
    }
    for bad in [
        r#"{"type":"use","entries":[[0,0]]}"#,
        r#"{"type":"resumed","entries":[[1,1],[1,2]]}"#,
        r#"{"type":"data","channel":256,"offset":0,"bytes_hex":""}"#,
        r#"{"type":"pong","value":0,"retransmitted":0,"sent":4294967296}"#,
        r#"{"type":"unknown","code":222}"#,
    ] {
        assert!(link(&format!(r#"{{"encode":{bad}}}"#)).is_err());
    }
    for bad in [
        r#"{"type":"frame","flags":256,"number":1,"capture_micros":1,"sample_hex":""}"#,
        r#"{"type":"report","flags":0,"last_frame":4294967296,"bytes_since_last":1,"capture_micros":1,"arrival_micros":0}"#,
        r#"{"type":"keyframe","body_hex":"00"}"#,
        r#"{"type":"update","type":"keyframe"}"#,
        r#"{"type":"update","scale":1,"scale":2}"#,
    ] {
        assert!(video(&format!(r#"{{"encode":{bad}}}"#)).is_err());
    }
    for (codec, lengths) in [
        (
            link as Codec,
            &[(1, 9), (2, 9), (5, 0), (6, 8), (7, 16), (10, 9), (11, 9), (14, 9)][..],
        ),
        (video, &[(3, 13), (17, 25), (18, 0)][..]),
    ] {
        for &(code, len) in lengths {
            for n in 0..=len + 1 {
                let variable = (code == 1 || code == 3) && n > len;
                assert_eq!(
                    codec(&frame(code, &vec![0; n]).to_string()).is_ok(),
                    n == len || variable
                );
            }
        }
    }
    for code in [8, 9] {
        for bad in [vec![0; 9], vec![1; 18], vec![1; 8], vec![1; 10]] {
            assert!(link(&frame(code, &bad).to_string()).is_err());
        }
    }
    for bad in [&[][..], &[0, 0], &[1], &[1, 0], &[1, 0, 2, 1], &[2, 0, 0]] {
        assert!(video(&frame(2, bad).to_string()).is_err());
    }
}

#[test]
fn measurements_survive_without_an_intermediate_float_rounding() {
    let n = "0.0038412291933418692";
    for (code, kind, fields) in [
        (7, "timing", format!(r#""kbps":1,"fps":2,"encode_ms":{n}"#)),
        (
            8,
            "encoding",
            format!(r#""width":2,"height":4,"fps":1,"scale":{n},"min_kbps":0,"max_kbps":1"#),
        ),
        (
            16,
            "start",
            format!(r#""max_size":2,"fps":1,"max_kbps":1,"codecs":[],"scale":{n}"#),
        ),
        (
            19,
            "update",
            format!(r#""path":{{"kind":"direct","via":"wifi","min_rtt_ms":{n}}}"#),
        ),
    ] {
        let wire = frame(code, format!("{{{fields}}}").as_bytes());
        let expected = format!(r#"{{"type":"{kind}",{fields}}}"#);
        assert_eq!(video(&wire.to_string()).unwrap(), expected);
        let encoded = video(&format!(r#"{{"encode":{expected}}}"#)).unwrap();
        assert_eq!(video(&encoded).unwrap(), expected);
    }
    for bad in ["true", "1e999", "[]", "{}", "\"1\""] {
        assert!(video(&format!(r#"{{"encode":{{"type":"update","scale":{bad}}}}}"#)).is_err());
    }
}

#[test]
fn future_peer_fields_are_ignored_but_local_typos_are_not_sent() {
    for (codec, raw) in [(link as Codec, LINK), (video, VIDEO)] {
        let doc: Value = serde_json::from_str(raw).unwrap();
        for case in doc["cases"].as_array().unwrap() {
            let mut local = case["expected"].clone();
            if local["type"] == "unknown" && local.get("body_hex").is_none() {
                local["body_hex"] = json!(&case["input"]["frame_hex"].as_str().unwrap()[10..]);
            }
            assert!(codec(&json!({"encode":local}).to_string()).is_ok());
            local["unexpected"] = json!(null);
            assert!(codec(&json!({"encode":local}).to_string()).is_err(), "{}", case["name"]);
        }
    }
    for (codec, bad) in [
        (video as Codec, json!({"type":"update","pause":true})),
        (
            video,
            json!({"type":"update","path":{"via":"wifi","kind":"relay","typo":null}}),
        ),
        (
            video,
            json!({"type":"start","max_size":1,"fps":1,"max_kbps":1,"codecs":[],"path":{"via":"wifi","kind":"relay","type":1}}),
        ),
        (video, json!({"type":"timing","kbps":1,"fps":30,"target_kbp":4000})),
        (
            link,
            json!({"type":"paths","paths":{"version":1,"token":"t","candidates":[],"typo_port":49321}}),
        ),
        (
            link,
            json!({"type":"paths","paths":{"version":1,"token":"t","candidates":[{"kind":"lan","addr":"a","typo":1}]}}),
        ),
    ] {
        assert!(codec(&json!({"encode":bad}).to_string()).is_err());
    }
    assert_eq!(
        project(link, &frame(4, br#"{"token":"t","future":1}"#)),
        json!({"type":"attach","token":"t"})
    );
    assert_eq!(
        project(video, &frame(19, br#"{"pause":true}"#)),
        json!({"type":"update"})
    );
}

#[test]
fn json_is_an_object_and_unknown_fields_do_not_survive() {
    for (codec, codes) in [(link as Codec, &[3, 4][..]), (video, &[1, 4, 5, 6, 7, 8, 16, 19][..])] {
        for &code in codes {
            for body in [
                b"".as_slice(),
                b"[]",
                b"null",
                b"{}{}",
                b"{",
                &[0xff],
                b"42",
                b"[\"token\"]",
            ] {
                assert!(codec(&frame(code, body).to_string()).is_err());
            }
        }
    }
    for (codec, code, body, expected) in [
        (
            link as Codec,
            3,
            r#"{"version":1,"token":"t","port":0,"cert":"","candidates":[{"kind":"lan","addr":"a","prefix":0,"new":0}]}"#,
            json!({"type":"paths","paths":{"version":1,"token":"t","candidates":[{"kind":"lan","addr":"a"}]}}),
        ),
        (video, 6, r#"{"future":1}"#, json!({"type":"resumed"})),
        (
            video,
            19,
            r#"{"scale":null,"paused":false,"type":"frame","path":{"kind":"direct","via":"wifi","future":true}}"#,
            json!({"type":"update","paused":false,"path":{"kind":"direct","via":"wifi"}}),
        ),
    ] {
        assert_eq!(project(codec, &frame(code, body.as_bytes())), expected);
        let encoded = project(codec, &json!({"encode":expected}));
        assert_eq!(project(codec, &encoded), expected);
    }
    assert!(video(&frame(19, br#"{"path":["direct","wifi"]}"#).to_string()).is_err());
    assert!(link(&frame(3, br#"{"version":1,"token":"t","candidates":[["lan","a",24]]}"#).to_string()).is_err());
}
