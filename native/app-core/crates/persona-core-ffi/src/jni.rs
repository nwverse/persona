//! JNI entry points for `persona.core.rustcore.NativeBridge` (android/core/rustcore). Kotlin calls them directly, with
//! no JNA and no C layer. The host's `changed` and `run` are looked up once and called on the core's worker thread,
//! which stays attached to the JVM.

use std::panic::{AssertUnwindSafe, catch_unwind};
use std::sync::Arc;
#[cfg(any(feature = "android-attribution", feature = "test-support"))]
use std::time::Duration;

use jni::JNIEnv;
use jni::JavaVM;
use jni::objects::{GlobalRef, JByteArray, JClass, JMethodID, JObject, JString};
use jni::signature::{Primitive, ReturnType};
#[cfg(any(feature = "android-attribution", feature = "test-support"))]
use jni::sys::jlongArray;
use jni::sys::{JNI_FALSE, JNI_TRUE, jboolean, jbyteArray, jint, jlong, jvalue};
use persona_core_runtime::Host;

use crate::{PersonaCore, create};

struct JHost {
    vm: JavaVM,
    host: GlobalRef,
    changed: JMethodID,
    changed_chat: Option<JMethodID>,
    run: JMethodID,
}

impl JHost {
    /// Calls a `void` method on the worker thread. Arguments must match the method's signature.
    fn call(&self, env: &mut JNIEnv, method: JMethodID, arguments: &[jvalue]) {
        let _ = unsafe {
            env.call_method_unchecked(
                self.host.as_obj(),
                method,
                ReturnType::Primitive(Primitive::Void),
                arguments,
            )
        };
        if env.exception_check().unwrap_or(false) {
            let _ = env.exception_clear();
        }
    }
}

impl Host for JHost {
    fn changed(&self, version: u64) {
        let Ok(mut env) = self.vm.attach_current_thread_permanently() else {
            return;
        };
        self.call(&mut env, self.changed, &[jvalue { j: version as jlong }]);
    }
    fn changed_chat(&self, chat: &str, version: u64) {
        let Some(method) = self.changed_chat else {
            self.changed(version);
            return;
        };
        let Ok(mut env) = self.vm.attach_current_thread_permanently() else {
            return;
        };
        let Ok(chat) = env.new_string(chat) else {
            if env.exception_check().unwrap_or(false) {
                let _ = env.exception_clear();
            }
            return;
        };
        self.call(
            &mut env,
            method,
            &[jvalue { l: chat.as_raw() }, jvalue { j: version as jlong }],
        );
        let _ = env.delete_local_ref(chat);
    }
    fn run(&self, effect: &[u8]) {
        let Ok(mut env) = self.vm.attach_current_thread_permanently() else {
            return;
        };
        let Ok(array) = env.byte_array_from_slice(effect) else {
            if env.exception_check().unwrap_or(false) {
                let _ = env.exception_clear();
            }
            return;
        };
        self.call(&mut env, self.run, &[jvalue { l: array.as_raw() }]);
        // The worker never returns to Java, so its local references are freed by hand.
        let _ = env.delete_local_ref(array);
    }
}

fn core(handle: jlong) -> Option<Arc<persona_core_runtime::Runtime>> {
    if handle == 0 {
        return None;
    }
    crate::runtime(handle as usize as *const PersonaCore)
}

fn optional_changed_chat(env: &mut JNIEnv, class: &jni::objects::JClass) -> Option<JMethodID> {
    match env.get_method_id(class, "changedChat", "(Ljava/lang/String;J)V") {
        Ok(method) => Some(method),
        Err(_) => {
            if env.exception_check().unwrap_or(false) {
                let _ = env.exception_clear();
            }
            None
        }
    }
}

fn boolean(value: bool) -> jboolean {
    if value { JNI_TRUE } else { JNI_FALSE }
}

#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_create(
    mut env: JNIEnv,
    _class: JClass,
    host: JObject,
    config: JByteArray,
) -> jlong {
    catch_unwind(AssertUnwindSafe(|| {
        let config = env.convert_byte_array(&config).ok()?;
        let class = env.get_object_class(&host).ok()?;
        let changed = env.get_method_id(&class, "changed", "(J)V").ok()?;
        let changed_chat = optional_changed_chat(&mut env, &class);
        let run = env.get_method_id(&class, "run", "([B)V").ok()?;
        let host = JHost {
            vm: env.get_java_vm().ok()?,
            host: env.new_global_ref(&host).ok()?,
            changed,
            changed_chat,
            run,
        };
        let handle = crate::next_handle();
        if handle == u64::MAX {
            return None;
        }
        create(&config, Arc::new(host), handle)
    }))
    .ok()
    .flatten()
    .map_or(0, |core| core as jlong)
}

#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_dispatch(
    env: JNIEnv,
    _class: JClass,
    handle: jlong,
    action: JByteArray,
) -> jboolean {
    let Some(runtime) = core(handle) else { return JNI_FALSE };
    catch_unwind(AssertUnwindSafe(|| {
        let Ok(action) = env.convert_byte_array(&action) else {
            return false;
        };
        // Move the Vec<u8> straight into the worker's channel; no second copy on the main thread.
        runtime.dispatch_owned(action)
    }))
    .map_or(JNI_FALSE, boolean)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_sync(
    env: JNIEnv,
    _class: JClass,
    handle: jlong,
    command: JByteArray,
) -> jbyteArray {
    catch_unwind(AssertUnwindSafe(|| {
        let reply = core(handle)?.sync(env.convert_byte_array(&command).ok()?)?;
        env.byte_array_from_slice(&reply).ok().map(JByteArray::into_raw)
    }))
    .ok()
    .flatten()
    .unwrap_or(std::ptr::null_mut())
}

#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_drain(
    mut env: JNIEnv,
    _class: JClass,
    handle: jlong,
    chat: JString,
) -> jbyteArray {
    let Some(runtime) = core(handle) else {
        return std::ptr::null_mut();
    };
    catch_unwind(AssertUnwindSafe(|| {
        let chat: String = env.get_string(&chat).ok()?.into();
        let patch = runtime.drain(&chat);
        env.byte_array_from_slice(&patch).ok().map(JByteArray::into_raw)
    }))
    .ok()
    .flatten()
    .unwrap_or(std::ptr::null_mut())
}

#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_drainLaunch(
    mut env: JNIEnv,
    _class: JClass,
    handle: jlong,
    scope: JString,
) -> jbyteArray {
    catch_unwind(AssertUnwindSafe(|| {
        let runtime = core(handle)?;
        let scope: String = env.get_string(&scope).ok()?.into();
        env.byte_array_from_slice(&runtime.drain_launch(&scope))
            .ok()
            .map(JByteArray::into_raw)
    }))
    .ok()
    .flatten()
    .unwrap_or(std::ptr::null_mut())
}

#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_flush(
    _env: JNIEnv,
    _class: JClass,
    handle: jlong,
    timeout_ms: jint,
) -> jboolean {
    if handle != 0 {
        boolean(unsafe { crate::persona_core_flush(handle as *mut PersonaCore, timeout_ms.max(0) as u32) })
    } else {
        JNI_FALSE
    }
}

#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_destroy(_env: JNIEnv, _class: JClass, handle: jlong) {
    if handle != 0 {
        unsafe { crate::persona_core_free(handle as *mut PersonaCore) }
    }
}

/// Projects the source-derived WebSocket envelope from one raw JSON document. Pure diagnostic function (#8955).
/// It does not route an event or use a runtime handle; malformed input returns an empty string.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectWireEnvelope<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let projection = persona_core_domain::wire_envelope::project(input.as_bytes())?;
        let json = serde_json::to_string(&projection).ok()?;
        env.new_string(json).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// Projects the Agents list from a JSON input string. Debug/test only: no Release Android export.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectSort<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let input: persona_core_domain::sort::Input = serde_json::from_str(&input).ok()?;
        let projection = persona_core_domain::sort::project(&input);
        let json = serde_json::to_string(&projection).ok()?;
        env.new_string(json).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// Complete Agents Needs You snapshot, for debug/test replay only. Never used by release counts.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectNeedsYou<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let projection = persona_core_domain::needs_you::project(&serde_json::from_str(&input).ok()?).ok()?;
        env.new_string(serde_json::to_string(&projection).ok()?).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// Assistant entry rows and counts. Debug/test only; no Release Android entry point or UI switch.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectEntries<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let projection = persona_core_domain::entries::project(&serde_json::from_str(&input).ok()?).ok()?;
        env.new_string(serde_json::to_string(&projection).ok()?).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// To-do list SOP replay only. No Release Android export or production count consumer.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectTriage<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let projection = persona_core_domain::triage::project(&serde_json::from_str(&input).ok()?).ok()?;
        env.new_string(serde_json::to_string(&projection).ok()?).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// Complete sidebar sections for host/debug replay only. No Release Android entry point.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectSidebarChats<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let snapshot = serde_json::from_str(&input).ok()?;
        let sections = persona_core_domain::sidebar_chats::project(&snapshot).ok()?;
        env.new_string(serde_json::to_string(&sections).ok()?).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// A rejected round returns no decision. Only the host and Android Debug export this replay.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectBackgroundFold<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::background_fold::project_json)
}

/// Ranked runtime session hits. Host/debug only; `[]` is a successful empty search, not a refusal.
#[cfg(all(feature = "session-search", not(feature = "release-android")))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectSessionSearch<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let hits = persona_core_domain::session_search::project(&serde_json::from_str(&input).ok()?).ok()?;
        env.new_string(serde_json::to_string(&hits).ok()?).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// One hub item, never a transcript or a fixture case. Host/debug only; failures return an empty string.
#[cfg(all(feature = "chat-search", not(feature = "release-android")))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectChatSearch<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let projection = persona_core_domain::chat_search::project(&serde_json::from_str(&input).ok()?).ok()?;
        env.new_string(serde_json::to_string(&projection).ok()?).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

#[cfg(not(feature = "release-android"))]
fn fold_summary<'a, T: serde::Serialize>(
    mut env: JNIEnv<'a>,
    input: JString<'a>,
    project: fn(&persona_core_domain::fold_changes::Input) -> T,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let run = serde_json::from_str(&input).ok()?;
        env.new_string(serde_json::to_string(&project(&run)).ok()?).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// Off-thread host/debug replay only. An empty string means the run was rejected.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectFoldChanges<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    fold_summary(env, input, persona_core_domain::fold_changes::project)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectFoldSources<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    fold_summary(env, input, persona_core_domain::fold_sources::project)
}

/// Inbox replay only. A rejected operation is not a successful empty snapshot.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectInbox<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let output = persona_core_domain::inbox::project_json(&input).unwrap_or_default();
        env.new_string(output).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// Host/debug replay only. Refusals are JSON, malformed requests return an empty string.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectDeepLinks<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let output = persona_core_domain::deep_links::project_json(&input).unwrap_or_default();
        env.new_string(output).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// Side-session replay only. An empty string is a refusal, not a valid empty inventory.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectSideFold<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let output = persona_core_domain::side_fold::project_json(&input).unwrap_or_default();
        env.new_string(output).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// Host/debug only. A valid request with no card returns `{}`, not the failure sentinel.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectCardActions<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let output = persona_core_domain::card_actions::project_json(&input).unwrap_or_default();
        env.new_string(output).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

#[cfg(not(feature = "release-android"))]
fn replay_value(run: impl FnOnce() -> Option<String>) -> String {
    catch_unwind(AssertUnwindSafe(run)).ok().flatten().unwrap_or_default()
}

#[cfg(all(test, not(feature = "release-android")))]
#[test]
fn replay_failure_keeps_the_empty_string_sentinel() {
    assert_eq!(replay_value(|| panic!("projection failed")), "");
    assert_eq!(replay_value(|| None), "");
    assert_eq!(replay_value(|| Some("false".into())), "false");
}

#[cfg(not(feature = "release-android"))]
fn replay_json<'a>(
    env: JNIEnv<'a>,
    input: JString<'a>,
    project: fn(&str) -> Result<String, &'static str>,
) -> JString<'a> {
    replay_string(env, |env| {
        if input.is_null() {
            return None;
        }
        let chars = env.get_string(&input).ok()?;
        // JavaStr's String conversion replaces unpaired surrogates. Reject them rather
        // than recognizing or returning a different message from the one supplied.
        let input = cesu8::from_java_cesu8(chars.to_bytes()).ok()?;
        project(&input).ok()
    })
}

#[cfg(not(feature = "release-android"))]
fn replay_string<'a>(mut env: JNIEnv<'a>, project: impl FnOnce(&mut JNIEnv<'a>) -> Option<String>) -> JString<'a> {
    let output = replay_value(|| {
        if env.exception_check().ok()? {
            return None;
        }
        project(&mut env)
    });
    // Conversion or projection may have failed without a JVM exception. In that
    // case Kotlin still needs a real empty string. Never allocate with an exception
    // pending, and never retry a failed NewStringUTF.
    catch_unwind(AssertUnwindSafe(|| {
        if env.exception_check().ok()? {
            return None;
        }
        env.new_string(output).ok()
    }))
    .ok()
    .flatten()
    .unwrap_or_default()
}

#[cfg(all(feature = "link-routing", not(feature = "release-android")))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectLinkRouting<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::link_routing::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectPermissionTitle<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::permission_title::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectInjected<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::injected::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectStarPrompt<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::star_prompt::project_json)
}

/// Host/debug only. Successful false and empty labels are JSON, not the failure sentinel.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectModelNames<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::model_names::project_json)
}

/// Host/debug only. An unknown extension still returns a complete JSON result.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectFileKinds<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::file_kinds::project_json)
}

/// Host/debug only. Replay a single event without touching any stored views.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectCountsViews<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::counts_views::project_json)
}

/// Host/debug only. Carry the signed count as JSON, never a floating-point JNI argument.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectTokenCount<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::token_count::project_json)
}

/// Off-thread tool display replay. The empty string signals failure, not JSON null or an empty subject.
#[cfg(all(feature = "tool-names", not(feature = "release-android")))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectToolNames<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::tool_names::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectReplyLanguage<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::reply_language::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectLookColors<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    rgba: JByteArray<'a>,
) -> JString<'a> {
    use persona_core_domain::look_colors;
    replay_string(env, |env| {
        let length = usize::try_from(env.get_array_length(&rgba).ok()?).ok()?;
        if !look_colors::valid_length(length) {
            return None;
        }
        look_colors::project_json(&env.convert_byte_array(&rgba).ok()?).ok()
    })
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectNavigation<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::navigation::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectUsageWindows<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::usage_windows::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectAgentNames<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::agent_names::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectForward<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::forward::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectTimeRule<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::time_rule::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectInputClip<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::input_clip::project_json)
}

macro_rules! export_replay {
    ($entry:ident, $($domain:ident)::+) => {
        #[cfg(not(feature = "release-android"))]
        #[unsafe(no_mangle)]
        pub extern "system" fn $entry<'a>(env: JNIEnv<'a>, _class: JClass<'a>, input: JString<'a>) -> JString<'a> {
            replay_json(env, input, persona_core_domain::$($domain)::+::project_json)
        }
    };
}

export_replay!(Java_persona_core_rustcore_NativeBridge_projectRewindEdit, rewind_edit);
export_replay!(Java_persona_core_rustcore_NativeBridge_projectSessionInfo, session_info);
export_replay!(
    Java_persona_core_rustcore_NativeBridge_projectProviderImportLink,
    provider_import_link
);
export_replay!(
    Java_persona_core_rustcore_NativeBridge_projectInboxSources,
    inbox_sources
);
#[cfg(feature = "chat-replay")]
export_replay!(Java_persona_core_rustcore_NativeBridge_projectBotSessions, bot_sessions);
#[cfg(feature = "chat-replay")]
export_replay!(
    Java_persona_core_rustcore_NativeBridge_projectPassedUpCards,
    passed_up_cards
);
#[cfg(feature = "chat-replay")]
export_replay!(Java_persona_core_rustcore_NativeBridge_projectChatExport, chat_export);
export_replay!(
    Java_persona_core_rustcore_NativeBridge_projectApprovalPolicy,
    approval_policy
);
#[cfg(feature = "frame-replay")]
export_replay!(Java_persona_core_rustcore_NativeBridge_projectScreenLink, screen_link);
#[cfg(feature = "frame-replay")]
export_replay!(Java_persona_core_rustcore_NativeBridge_projectScreenVideo, screen_video);
#[cfg(feature = "screen-tiers")]
export_replay!(
    Java_persona_core_rustcore_NativeBridge_projectScreenTierLadder,
    screen_tiers::ladder
);
#[cfg(feature = "screen-tiers")]
export_replay!(
    Java_persona_core_rustcore_NativeBridge_projectScreenTierSignals,
    screen_tiers::signals
);
#[cfg(feature = "screen-tiers")]
export_replay!(
    Java_persona_core_rustcore_NativeBridge_projectScreenTierPolicy,
    screen_tiers::policy
);
export_replay!(Java_persona_core_rustcore_NativeBridge_projectTodoWrites, todo_writes);
export_replay!(Java_persona_core_rustcore_NativeBridge_projectComments, comments);
export_replay!(Java_persona_core_rustcore_NativeBridge_projectMapTiles, map_tiles);
// Only the host test source set declares these methods. The replay macro excludes Android Release.
#[cfg(feature = "meeting-echo")]
export_replay!(
    Java_persona_core_rustcore_NativeMeetingReplay_projectMeetingEcho,
    meeting_echo
);
#[cfg(feature = "status-replay")]
export_replay!(
    Java_persona_core_rustcore_NativeMeetingReplay_projectMeetingTranscriptionProblems,
    meeting_transcription_problems
);
#[cfg(feature = "status-replay")]
export_replay!(
    Java_persona_core_rustcore_NativeMeetingReplay_projectCapabilityMatrix,
    capability_matrix
);
#[cfg(feature = "snapshot-replay")]
export_replay!(
    Java_persona_core_rustcore_NativeBridge_projectSpeakersAlign,
    speakers_align
);
#[cfg(feature = "snapshot-replay")]
export_replay!(
    Java_persona_core_rustcore_NativeBridge_projectAgentHighlights,
    agent_highlights
);
#[cfg(feature = "snapshot-replay")]
export_replay!(Java_persona_core_rustcore_NativeBridge_projectTodoPush, todo_push);
#[cfg(feature = "lookup-background-presets")]
export_replay!(
    Java_persona_core_rustcore_NativeLookupReplay_projectPeopleLookupBounds,
    people_lookup_bounds
);
#[cfg(feature = "lookup-background-presets")]
export_replay!(
    Java_persona_core_rustcore_NativeLookupReplay_projectMainChatBackground,
    main_chat_background
);
#[cfg(feature = "lookup-background-presets")]
export_replay!(
    Java_persona_core_rustcore_NativeLookupReplay_projectOnboardPresets,
    onboard_presets
);
#[cfg(feature = "handoff-replay")]
export_replay!(
    Java_persona_core_rustcore_NativeBridge_projectPreviewHandoff,
    preview_handoff
);
#[cfg(feature = "handoff-replay")]
export_replay!(
    Java_persona_core_rustcore_NativeBridge_projectPlanContinuation,
    plan_continuation
);
#[cfg(feature = "handoff-replay")]
export_replay!(
    Java_persona_core_rustcore_NativeBridge_projectPersonaCards,
    persona_cards
);
#[cfg(feature = "halfclose-handoff-plan")]
export_replay!(
    Java_persona_core_rustcore_NativeHandoffReplay_projectPortHalfclose,
    port_halfclose
);
#[cfg(feature = "halfclose-handoff-plan")]
export_replay!(
    Java_persona_core_rustcore_NativeHandoffReplay_projectHandoffTodoSync,
    handoff_todo_sync
);
#[cfg(feature = "halfclose-handoff-plan")]
export_replay!(
    Java_persona_core_rustcore_NativeHandoffReplay_projectPlanSnapshot,
    plan_snapshot
);

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectGraphLayout<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::graph_layout::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectMinutesWait<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::minutes_wait::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectPromptCache<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::prompt_cache::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectDueGroups<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::due_groups::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectAttentionDecay<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::attention_decay::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectScreenInput<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::screen_input::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectTodoCounts<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::todo_counts::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectPrefScope<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::pref_scope::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectFileTypesExt<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::file_types::project_ext_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectFileTypes<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    head: JByteArray<'a>,
) -> JString<'a> {
    use persona_core_domain::file_types;
    replay_string(env, |env| {
        if head.is_null() || usize::try_from(env.get_array_length(&head).ok()?).ok()? > file_types::MAX_REPLAY_BYTES {
            return None;
        }
        file_types::project_json(&env.convert_byte_array(&head).ok()?).ok()
    })
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectTimelineHighlights<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::timeline_highlights::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectTodoWait<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::todo_wait::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectOnboarding<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::onboarding::project_json)
}

/// Projects a session_state or hub_state fixture through the same pure host adapter as ArkTS. Debug/test only: no
/// Release Android export, production adapter or persisted client state.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectState<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let input: persona_core_domain::state::FixtureInput = serde_json::from_str(&input).ok()?;
        let projection = persona_core_domain::state::project_fixture(&input).ok()?;
        let json = serde_json::to_string(&projection).ok()?;
        env.new_string(json).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// Projects static transcript rows into turns from a JSON input string. Pure function, no runtime handle needed.
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectTurns<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let input: persona_core_domain::turns::Input = serde_json::from_str(&input).ok()?;
        let projection = persona_core_domain::turns::project(&input);
        let json = serde_json::to_string(&projection).ok()?;
        env.new_string(json).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// Splits streamed text into finished blocks and an unfinished tail. Pure function, no runtime handle needed.
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectStreamChunks<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let input: persona_core_domain::stream_chunks::Input = serde_json::from_str(&input).ok()?;
        let projection = persona_core_domain::stream_chunks::split(&input);
        let json = serde_json::to_string(&projection).ok()?;
        env.new_string(json).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// Repairs only an open code fence and reports this slice's code/text end state. Pure function, no runtime handle.
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectStreamRepair<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let input: persona_core_domain::stream_repair::Input = serde_json::from_str(&input).ok()?;
        let projection = persona_core_domain::stream_repair::project(&input);
        let json = serde_json::to_string(&projection).ok()?;
        env.new_string(json).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// Applies a caller-supplied drawn-info predicate to Apple's still-open picture fence. Pure function, no runtime.
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectPlainOpenFence<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let input: persona_core_domain::stream_repair::PlainFenceInput = serde_json::from_str(&input).ok()?;
        let projection = persona_core_domain::stream_repair::plain_open_fence(&input);
        let json = serde_json::to_string(&projection).ok()?;
        env.new_string(json).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// Applies one question-answer operation from a JSON input string. Debug/test only: no Release Android export.
/// The pure projection runs on a bounded Rust worker; the caller waits at most one second.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectAnswer<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let json = crate::answer_shadow::call(crate::answer_shadow::Operation::Project, input)?;
        env.new_string(json).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// Formats a question option's display text and recommendation flag. Debug/test only: no Release Android export.
/// The pure projection runs on the same bounded worker as question answers.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_displayAnswer<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let label: String = env.get_string(&input).ok()?.into();
        let json = crate::answer_shadow::call(crate::answer_shadow::Operation::Display, label)?;
        env.new_string(json).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// Projects background-task calls, descriptions and notice status sequences from JSON items. Pure function.
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectTaskIndex<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let input: persona_core_domain::task_index::Input = serde_json::from_str(&input).ok()?;
        let projection = persona_core_domain::task_index::project(&input);
        let json = serde_json::to_string(&projection).ok()?;
        env.new_string(json).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

/// Projects the viewed-image strip for the first represented work group in a lines input. Pure function.
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectViewedImages<'a>(
    mut env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    catch_unwind(AssertUnwindSafe(|| {
        let input: String = env.get_string(&input).ok()?.into();
        let input: persona_core_domain::viewed_images::Input = serde_json::from_str(&input).ok()?;
        let projection = persona_core_domain::viewed_images::project(&input)?;
        let json = serde_json::to_string(&projection).ok()?;
        env.new_string(json).ok()
    }))
    .ok()
    .flatten()
    .or_else(|| env.new_string("").ok())
    .unwrap_or_default()
}

#[cfg(any(feature = "android-attribution", feature = "test-support"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeDiagnostics_enableDiagnostics(
    _env: JNIEnv,
    _class: JClass,
    handle: jlong,
) {
    let _ = catch_unwind(AssertUnwindSafe(|| {
        if let Some(runtime) = core(handle) {
            runtime.enable_diagnostics();
        }
    }));
}

#[cfg(feature = "test-support")]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeDiagnostics_lease(
    _env: JNIEnv,
    _class: JClass,
    handle: jlong,
) -> jboolean {
    boolean(core(handle).is_some())
}

#[cfg(any(feature = "android-attribution", feature = "test-support"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeDiagnostics_flushDiagnostic(
    _env: JNIEnv,
    _class: JClass,
    handle: jlong,
    timeout_ms: jint,
) -> jboolean {
    let Some(runtime) = core(handle) else { return JNI_FALSE };
    let timeout = Duration::from_millis(timeout_ms.max(0) as u64);
    catch_unwind(AssertUnwindSafe(|| runtime.flush(timeout))).map_or(JNI_FALSE, boolean)
}

#[cfg(any(feature = "android-attribution", feature = "test-support"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeDiagnostics_diagnostics(
    env: JNIEnv,
    _class: JClass,
    handle: jlong,
) -> jlongArray {
    let Some(runtime) = core(handle) else {
        return std::ptr::null_mut();
    };
    let counters = catch_unwind(AssertUnwindSafe(|| runtime.diagnostics())).unwrap_or_default();
    env.new_long_array(counters.len() as i32)
        .and_then(|array| {
            env.set_long_array_region(&array, 0, &counters)?;
            Ok(array.into_raw())
        })
        .unwrap_or(std::ptr::null_mut())
}

/// Only the host and Android Debug export these replays. Empty means no decision.
#[cfg(all(feature = "agent-bots", not(feature = "release-android")))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectAgentBots<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::agent_bots::project_json)
}

#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub extern "system" fn Java_persona_core_rustcore_NativeBridge_projectAttention<'a>(
    env: JNIEnv<'a>,
    _class: JClass<'a>,
    input: JString<'a>,
) -> JString<'a> {
    replay_json(env, input, persona_core_domain::attention::project_json)
}
