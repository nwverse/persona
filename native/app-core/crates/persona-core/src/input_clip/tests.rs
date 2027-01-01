//! Deliberately slow reference: rediscover attached containers and encode the complete
//! candidate after each removal. No priority queue, size deltas or preorder IDs.

use super::{Document, Encoding, MARKER};
use serde_json::{Value, json};

fn widest(value: &Value, path: &str, arrays: bool, best: &mut (usize, String)) {
    match value {
        Value::Array(entries) => {
            if arrays && entries.len() > best.0 {
                *best = (entries.len(), path.to_owned());
            }
            for (i, item) in entries.iter().enumerate() {
                widest(item, &format!("{path}/{i}"), arrays, best);
            }
        }
        Value::Object(fields) => {
            if !arrays && fields.len() > best.0 {
                *best = (fields.len(), path.to_owned());
            }
            for (key, item) in fields {
                widest(item, &format!("{path}/{key}"), arrays, best);
            }
        }
        _ => (),
    }
}

fn reference(mut value: Value, original: usize, key: &str, encoding: Encoding) -> Vec<(usize, Value)> {
    let mut states = Vec::new();
    let (mut items, mut fields) = (0, 0);
    loop {
        let mut marked = value.clone();
        let note = format!("Omitted {items} array items and {fields} object fields.\n…（已截断，共 {original} 字节）");
        marked[key] = json!({ "note": note });
        let mut bytes = marked.to_string();
        if encoding == Encoding::Go {
            bytes = bytes.replace('\u{2028}', "\\u2028").replace('\u{2029}', "\\u2029");
        }
        states.push((bytes.len(), marked));
        let mut best = (0, String::new());
        widest(&value, "", true, &mut best);
        if best.0 > 0 {
            value.pointer_mut(&best.1).unwrap().as_array_mut().unwrap().pop();
            items += 1;
        } else {
            widest(&value, "", false, &mut best);
            if best.0 == 0 {
                break;
            }
            let object = value.pointer_mut(&best.1).unwrap().as_object_mut().unwrap();
            let last = object.keys().max().unwrap().clone();
            object.remove(&last);
            fields += 1;
        }
    }
    states
}

#[test]
fn borrowed_tokens_still_follow_each_encoder() {
    use super::{MAX_INPUT, clip};
    // Force a re-encode even for Go. Integers can pass through unchanged;
    // negative zero, exponent form and large integers depend on the encoder.
    let numbers = r#"[-0,0,1,999999999999999,-999999999999999,1.0,1e1,9007199254740993]"#;
    let raw = format!(r#"{{"a":{numbers},"b":"plain/🦀","c":"\u0061","d":"{}"}}"#, '\u{2028}');
    let padded = format!("{raw:MAX_INPUT$} ");
    for (mode, zero, separator) in [(Encoding::Go, "-0", "\\u2028"), (Encoding::Sdk, "0", "\u{2028}")] {
        let expected = format!(
            r#"{{"a":[{zero},0,1,999999999999999,-999999999999999,1,10,9007199254740992],"b":"plain/🦀","c":"a","d":"{separator}"}}"#
        );
        assert_eq!(clip(&padded, mode).unwrap(), expected);
    }
}

#[test]
fn bounded_tail_removals_match_naive_reencoding() {
    let wide: serde_json::Map<_, _> = (0..111).map(|i| (i.to_string(), json!(i))).collect();
    for mut value in [
        json!({"𐀀":[[3,4],[5,6]],"\u{e000}":[[1,2],[3,4]],"a":{"10":[true,null],"2":["\u{2028}","\u{2029}"]}}),
        json!({"b":[[1,2,3],[],{"gone":[1,2,3]}], "a":{"rows":["a","b","c"], "nested":wide}}),
        json!({"a":[0],"values":vec!["x";111], "z":{ "foo":1,"bar":2 }}),
    ] {
        for key in [MARKER, "zz_persona_clipped_2", "zz_persona_clipped_3"] {
            let raw = value.to_string();
            for mode in [Encoding::Go, Encoding::Sdk] {
                let states = reference(value.clone(), 99999, key, mode);
                let mut transitions = 0;
                for pair in states.windows(2) {
                    let (limit, expected) = &pair[1];
                    // Check both ends of the interval for which this exact removal is minimal.
                    for budget in [*limit, pair[0].0 - 1] {
                        let mut doc = Document::read(serde_json::from_str(&raw).unwrap(), mode).unwrap();
                        let size = doc.shorten_strings(doc.encoded_size());
                        let predicted = doc.prune(size, 99999, budget);
                        assert_eq!(predicted, *limit);
                        let actual = doc.render(predicted);
                        assert_eq!(actual.len(), *limit);
                        assert!(actual.len() <= budget);
                        assert_eq!(serde_json::from_str::<Value>(&actual).unwrap(), *expected);
                        transitions += 1;
                    }
                }
                assert!(transitions >= 20);
            }
            value[key] = json!("user value");
        }
    }
}
