//! The core's entry points (docs/plans/plan-rust-core.md, "The boundary: a few entry points and bytes"): C functions
//! that Swift calls directly (`include/persona_core.h`) and JNI functions that Kotlin declares as `external fun`
//! (`jni`). Both carry bincode-encoded wire types. A panic never crosses the boundary: each entry point catches it and
//! returns its failure value.

#[cfg(not(feature = "release-android"))]
mod answer_shadow;
mod jni;

use std::collections::HashMap;
use std::ffi::c_void;
use std::panic::{AssertUnwindSafe, catch_unwind};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex, PoisonError};
use std::time::Duration;

use persona_core_runtime::wire;
use persona_core_runtime::{Host, Runtime};

/// The C client's callbacks (`PersonaCoreHost`).
#[repr(C)]
pub struct PersonaCoreHost {
    pub context: *mut c_void,
    pub changed: Option<unsafe extern "C" fn(*mut c_void, u64)>,
    pub run: Option<unsafe extern "C" fn(*mut c_void, *const u8, usize)>,
    pub release: Option<unsafe extern "C" fn(*mut c_void)>,
}

/// An optional targeted wake callback, registered separately from the stable four-field PersonaCoreHost ABI.
#[derive(Clone, Copy)]
#[repr(transparent)]
pub struct PersonaCoreChatCallback(pub unsafe extern "C" fn(*mut c_void, *const u8, usize, u64));

/// The header requires `changed` and `run` to be callable from any thread with this context.
struct CHost {
    host: PersonaCoreHost,
    handle: u64,
}
unsafe impl Send for CHost {}
unsafe impl Sync for CHost {}

impl Host for CHost {
    fn changed(&self, version: u64) {
        if let Some(changed) = self.host.changed {
            unsafe { changed(self.host.context, version) }
        }
    }
    fn changed_chat(&self, chat: &str, version: u64) {
        let callback = cores()
            .as_ref()
            .and_then(|entries| entries.get(&self.handle).and_then(|entry| entry.changed_chat));
        if let Some(changed) = callback {
            unsafe { (changed.0)(self.host.context, chat.as_ptr(), chat.len(), version) }
        } else {
            self.changed(version);
        }
    }
    fn run(&self, effect: &[u8]) {
        if let Some(run) = self.host.run {
            unsafe { run(self.host.context, effect.as_ptr(), effect.len()) }
        }
    }
}

impl Drop for CHost {
    fn drop(&mut self) {
        if let Some(release) = self.host.release {
            unsafe { release(self.host.context) }
        }
    }
}

/// An opaque handle ID, never dereferenced. A call leases its runtime before releasing the registry lock.
pub struct PersonaCore {
    _private: (),
}

static NEXT_HANDLE: AtomicU64 = AtomicU64::new(1);
struct CoreEntry {
    runtime: Arc<Runtime>,
    changed_chat: Option<PersonaCoreChatCallback>,
}

static CORES: Mutex<Option<HashMap<u64, CoreEntry>>> = Mutex::new(None);
#[cfg(feature = "test-support")]
static DRAIN_STARTED: Mutex<Option<(u64, std::sync::mpsc::Sender<()>)>> = Mutex::new(None);

fn cores() -> std::sync::MutexGuard<'static, Option<HashMap<u64, CoreEntry>>> {
    CORES.lock().unwrap_or_else(PoisonError::into_inner)
}

fn runtime(core: *const PersonaCore) -> Option<Arc<Runtime>> {
    if core.is_null() {
        return None;
    }
    cores()
        .as_ref()?
        .get(&(core.expose_provenance() as u64))
        .map(|entry| entry.runtime.clone())
}

#[cfg(feature = "test-support")]
#[doc(hidden)]
pub fn notify_drain_started_for_test(core: *mut PersonaCore, sender: std::sync::mpsc::Sender<()>) {
    let previous = DRAIN_STARTED
        .lock()
        .unwrap_or_else(PoisonError::into_inner)
        .replace((core.expose_provenance() as u64, sender));
    assert!(previous.is_none(), "only one drain-start observer may be installed");
}

fn close(core: *mut PersonaCore) {
    if core.is_null() {
        return;
    }
    let removed = cores()
        .as_mut()
        .and_then(|cores| cores.remove(&(core.expose_provenance() as u64)));
    if let Some(entry) = removed {
        entry.runtime.shutdown();
    }
}

#[repr(C)]
pub struct PersonaCoreBytes {
    pub data: *mut u8,
    pub length: usize,
    pub capacity: usize,
}

impl PersonaCoreBytes {
    fn empty() -> Self {
        PersonaCoreBytes {
            data: std::ptr::null_mut(),
            length: 0,
            capacity: 0,
        }
    }
    fn from_vec(bytes: Vec<u8>) -> Self {
        let mut bytes = std::mem::ManuallyDrop::new(bytes);
        PersonaCoreBytes {
            data: bytes.as_mut_ptr(),
            length: bytes.len(),
            capacity: bytes.capacity(),
        }
    }
}

/// # Safety
/// `pointer` is null with `length` 0, or valid for `length` bytes.
unsafe fn slice<'a>(pointer: *const u8, length: usize) -> &'a [u8] {
    if pointer.is_null() || length == 0 {
        &[]
    } else {
        unsafe { std::slice::from_raw_parts(pointer, length) }
    }
}

pub(crate) fn next_handle() -> u64 {
    NEXT_HANDLE.fetch_add(1, Ordering::Relaxed)
}

pub(crate) fn create(config: &[u8], host: Arc<dyn Host>, handle: u64) -> Option<*mut PersonaCore> {
    let config = wire::CoreConfig::from_bytes(config).ok()?;
    let runtime = Arc::new_cyclic(|_| {
        let mut runtime = Runtime::with_config(host, config);
        runtime.set_explicit_shutdown();
        runtime
    });
    if handle == u64::MAX {
        // Reserve zero for null and never wrap an ID while a client may still hold it.
        NEXT_HANDLE.store(u64::MAX, Ordering::Relaxed);
        return None;
    }
    cores().get_or_insert_with(HashMap::new).insert(
        handle,
        CoreEntry {
            runtime,
            changed_chat: None,
        },
    );
    Some(handle as *mut PersonaCore)
}

/// # Safety
/// `config` is valid for `length` bytes; the host's callbacks follow `persona_core.h`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_new(host: PersonaCoreHost, config: *const u8, length: usize) -> *mut PersonaCore {
    let handle = crate::next_handle();
    if handle == u64::MAX {
        NEXT_HANDLE.store(u64::MAX, Ordering::Relaxed);
        return std::ptr::null_mut();
    }
    let host = CHost { host, handle };
    let config = unsafe { slice(config, length) };
    catch_unwind(AssertUnwindSafe(|| create(config, Arc::new(host), handle)))
        .ok()
        .flatten()
        .unwrap_or(std::ptr::null_mut())
}

/// # Safety
/// `core` is live and owned by the caller. `callback` remains valid until the core is closed.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_set_changed_chat(
    core: *mut PersonaCore,
    callback: PersonaCoreChatCallback,
) -> bool {
    let handle = core.expose_provenance() as u64;
    let mut entries = cores();
    let Some(entry) = entries.as_mut().and_then(|entries| entries.get_mut(&handle)) else {
        return false;
    };
    entry.changed_chat = Some(callback);
    true
}

/// # Safety
/// `core` is a live ID returned by `persona_core_new`, or null. Calls racing `persona_core_free` either lease the
/// runtime before closure or fail; an ID is never dereferenced and is not reused while this process runs.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_dispatch(core: *mut PersonaCore, action: *const u8, length: usize) -> bool {
    let action = unsafe { slice(action, length) };
    catch_unwind(AssertUnwindSafe(|| {
        let Some(runtime) = runtime(core) else { return false };
        runtime.dispatch(action)
    }))
    .unwrap_or(false)
}

/// # Safety
/// `core` is a live ID returned by `persona_core_new`, or null. Calls racing `persona_core_free` either lease the
/// runtime before closure or fail; an ID is never dereferenced and is not reused while this process runs.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_drain(
    core: *mut PersonaCore,
    chat: *const u8,
    length: usize,
) -> PersonaCoreBytes {
    let Some(runtime) = runtime(core) else {
        // Android treats a closed handle as no patch. Preserve an empty encoded patch for a live, unchanged chat.
        return PersonaCoreBytes::empty();
    };
    let Ok(chat) = std::str::from_utf8(unsafe { slice(chat, length) }) else {
        return PersonaCoreBytes::empty();
    };
    #[cfg(feature = "test-support")]
    if DRAIN_STARTED
        .lock()
        .unwrap_or_else(PoisonError::into_inner)
        .as_ref()
        .is_some_and(|(handle, _)| *handle == core.expose_provenance() as u64)
        && let Some((_, observer)) = DRAIN_STARTED.lock().unwrap_or_else(PoisonError::into_inner).take()
    {
        let _ = observer.send(());
    }
    catch_unwind(AssertUnwindSafe(|| runtime.drain(chat)))
        .map_or_else(|_| PersonaCoreBytes::empty(), PersonaCoreBytes::from_vec)
}

/// # Safety
/// As for `persona_core_drain`; `scope` is valid for `length` bytes. A null/zero pair means the default scope.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_drain_launch(
    core: *mut PersonaCore,
    scope: *const u8,
    length: usize,
) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        if scope.is_null() && length != 0 {
            return None;
        }
        let scope = std::str::from_utf8(unsafe { slice(scope, length) }).ok()?;
        Some(runtime(core)?.drain_launch(scope))
    }))
    .ok()
    .flatten()
    .map_or_else(PersonaCoreBytes::empty, PersonaCoreBytes::from_vec)
}

/// Send one SyncCommand to the worker and wait for the matching SyncReply. See `persona_core.h`.
/// # Safety
/// `core` is an opaque runtime ID or null. `command` is valid for `length` bytes during this call.
#[cfg(not(all(target_os = "android", feature = "release-android")))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_sync(
    core: *mut PersonaCore,
    command: *const u8,
    length: usize,
) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        runtime(core)?.sync(unsafe { slice(command, length) }.to_vec())
    }))
    .ok()
    .flatten()
    .map_or_else(PersonaCoreBytes::empty, PersonaCoreBytes::from_vec)
}

/// # Safety
/// `bytes` came from a PersonaCoreBytes-returning entry point and is freed once.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_bytes_free(bytes: PersonaCoreBytes) {
    if !bytes.data.is_null() {
        drop(unsafe { Vec::from_raw_parts(bytes.data, bytes.length, bytes.capacity) });
    }
}

/// # Safety
/// `core` is a live ID returned by `persona_core_new`, or null. Calls racing `persona_core_free` either lease the
/// runtime before closure or fail; an ID is never dereferenced and is not reused while this process runs.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_flush(core: *mut PersonaCore, timeout_ms: u32) -> bool {
    catch_unwind(AssertUnwindSafe(|| {
        let Some(runtime) = runtime(core) else { return false };
        runtime.flush(Duration::from_millis(timeout_ms.into()))
    }))
    .unwrap_or(false)
}

/// # Safety
/// `core` came from `persona_core_new` and is freed once.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_free(core: *mut PersonaCore) {
    if !core.is_null() {
        let _ = catch_unwind(AssertUnwindSafe(|| close(core)));
    }
}

/// Decodes a UTF-8 JSON projection input. Every pure projection entry point shares the sort contract: the input is
/// one JSON document, the output is one JSON document, and any decode, projection or encode failure returns an empty
/// buffer instead of an error string.
fn json_input<T: serde::de::DeserializeOwned>(input: *const u8, length: usize) -> Option<T> {
    let input = unsafe { slice(input, length) };
    let input_str = std::str::from_utf8(input).ok()?;
    serde_json::from_str::<T>(input_str).ok()
}

fn json_output<T: serde::Serialize>(projection: &T) -> PersonaCoreBytes {
    match serde_json::to_string(projection) {
        Ok(json) => PersonaCoreBytes::from_vec(json.into_bytes()),
        Err(_) => PersonaCoreBytes::empty(),
    }
}

/// Decodes one WebSocket frame through the production transport decoder. The result is a JSON classification used by
/// host binding tests; a refusal carries only the same code and protocol keys as `DecodeError`. No core handle.
/// `Frame::Other` is `{"frame":"other"}`; an `items` frame reports its identity and count. This does not decode any
/// other event's associated payload.
///
/// # Safety
/// `input` is valid for `length` bytes of UTF-8 JSON.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_transport_frame(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let input = unsafe { slice(input, length) };
        let result = match persona_core_domain::transport::decode_frame(input) {
            Ok(persona_core_domain::transport::Frame::Other) => serde_json::json!({"frame": "other"}),
            Ok(persona_core_domain::transport::Frame::Items(frame)) => serde_json::json!({
                "frame": "items", "machine_id": frame.machine_id, "session_id": frame.session_id,
                "item_count": frame.items.len(),
            }),
            Err(error) => serde_json::json!({"error": {"code": error.code(), "detail": error.detail()}}),
        };
        json_output(&result)
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Projects the Agents list from a JSON input. The input is a UTF-8 JSON document matching `persona_core::sort::Input`;
/// the returned bytes are a UTF-8 JSON document matching `persona_core::sort::Projection`. This is a pure function: no
/// core handle, no dispatch, no drain. The caller frees the result with `persona_core_bytes_free`.
///
/// # Safety
/// `input` is valid for `length` bytes of UTF-8 JSON.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_sort(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let Some(input) = json_input::<persona_core_domain::sort::Input>(input, length) else {
            return PersonaCoreBytes::empty();
        };
        json_output(&persona_core_domain::sort::project(&input))
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Projects one complete Agents snapshot. Same buffer ownership as `persona_core_project_sort`;
/// a malformed snapshot returns an empty buffer, not a zero count.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_needs_you(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let projection =
            json_input(input, length).and_then(|input| persona_core_domain::needs_you::project(&input).ok());
        projection.as_ref().map_or_else(PersonaCoreBytes::empty, json_output)
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Projects a caller-timed Assistant entries snapshot. Never shipped in the Android release library.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_entries(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let projection = json_input(input, length).and_then(|input| persona_core_domain::entries::project(&input).ok());
        projection.as_ref().map_or_else(PersonaCoreBytes::empty, json_output)
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Projects one To-do decision, group list or set of related keys. Never shipped in Android Release.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_triage(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let projection = json_input(input, length).and_then(|input| persona_core_domain::triage::project(&input).ok());
        projection.as_ref().map_or_else(PersonaCoreBytes::empty, json_output)
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Projects one sidebar snapshot off the UI thread. Not exported by Android Release.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_sidebar_chats(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let Some(input) = json_input(input, length) else {
            return PersonaCoreBytes::empty();
        };
        persona_core_domain::sidebar_chats::project(&input)
            .as_ref()
            .map_or_else(|_| PersonaCoreBytes::empty(), json_output)
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Projects one settled background round. Not exported by Android Release.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_background_fold(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::background_fold::project_json) }
}

/// Searches a caller-timed session snapshot. A successful query with no hits returns `[]`.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(all(feature = "session-search", not(feature = "release-android")))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_session_search(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let hits =
            json_input(input, length).and_then(|input| persona_core_domain::session_search::project(&input).ok());
        hits.as_ref().map_or_else(PersonaCoreBytes::empty, json_output)
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Ordered searchable fields and the nullable assistant index for one hub item. Host/debug only.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(all(feature = "chat-search", not(feature = "release-android")))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_chat_search(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let projection =
            json_input(input, length).and_then(|input| persona_core_domain::chat_search::project(&input).ok());
        projection.as_ref().map_or_else(PersonaCoreBytes::empty, json_output)
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Projects one unfolded work run into its ordered file changes. Host/debug only on Android.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_fold_changes(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        json_input(input, length)
            .as_ref()
            .map_or_else(PersonaCoreBytes::empty, |run| {
                json_output(&persona_core_domain::fold_changes::project(run))
            })
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Projects one unfolded work run into its ordered web sources. Host/debug only on Android.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_fold_sources(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        json_input(input, length)
            .as_ref()
            .map_or_else(PersonaCoreBytes::empty, |run| {
                json_output(&persona_core_domain::fold_sources::project(run))
            })
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Projects one Inbox operation. The caller frees the owned result, including an empty result on failure.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_inbox(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let json = std::str::from_utf8(unsafe { slice(input, length) }).ok()?;
        let result = persona_core_domain::inbox::project_json(json).ok()?;
        Some(PersonaCoreBytes::from_vec(result.into_bytes()))
    }))
    .ok()
    .flatten()
    .unwrap_or_else(PersonaCoreBytes::empty)
}

/// Projects one deep link off the UI thread. Even a refused URL returns a JSON result.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_deep_links(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let json = std::str::from_utf8(unsafe { slice(input, length) }).ok()?;
        let result = persona_core_domain::deep_links::project_json(json).ok()?;
        Some(PersonaCoreBytes::from_vec(result.into_bytes()))
    }))
    .ok()
    .flatten()
    .unwrap_or_else(PersonaCoreBytes::empty)
}

/// Replays side-session placements, root states and card routes. Never shipped in Android Release.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_side_fold(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let Some(snapshot) = json_input(input, length) else {
            return PersonaCoreBytes::empty();
        };
        persona_core_domain::side_fold::project(&snapshot)
            .as_ref()
            .map_or_else(|_| PersonaCoreBytes::empty(), json_output)
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Replays one pending card. A valid record with no card still returns an owned JSON object.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_card_actions(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let json = std::str::from_utf8(unsafe { slice(input, length) }).ok()?;
        let result = persona_core_domain::card_actions::project_json(json).ok()?;
        Some(PersonaCoreBytes::from_vec(result.into_bytes()))
    }))
    .ok()
    .flatten()
    .unwrap_or_else(PersonaCoreBytes::empty)
}

#[cfg(not(feature = "release-android"))]
unsafe fn replay_json(
    input: *const u8,
    length: usize,
    project: fn(&str) -> Result<String, &'static str>,
) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let json = std::str::from_utf8(unsafe { slice(input, length) }).ok()?;
        Some(PersonaCoreBytes::from_vec(project(json).ok()?.into_bytes()))
    }))
    .ok()
    .flatten()
    .unwrap_or_else(PersonaCoreBytes::empty)
}

/// Classifies a literal host without resolving or opening it.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(all(feature = "link-routing", not(feature = "release-android")))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_link_routing(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::link_routing::project_json) }
}

/// Picks a localization key, never grants a permission.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_permission_title(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::permission_title::project_json) }
}

/// Legacy text recognition. An ordinary message returns owned JSON `null`.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_injected(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::injected::project_json) }
}

/// Replays one caller-timed device prompt event without persisting state.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_star_prompt(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::star_prompt::project_json) }
}

/// Replays one display operation. Even an empty label is JSON, not the failure sentinel.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_model_names(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::model_names::project_json) }
}

/// Classifies a filename for display. Does not open the path.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_file_kinds(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::file_kinds::project_json) }
}

/// Replays a kept-view transition. No views is a successful result, not the failure sentinel.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_counts_views(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::counts_views::project_json) }
}

/// Formats one signed token count for display.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_token_count(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::token_count::project_json) }
}

/// Replays one tool display request. Even a missing label has an owned JSON result (`null`).
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(all(feature = "tool-names", not(feature = "release-android")))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_tool_names(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::tool_names::project_json) }
}

/// Replay reply language and the three translation offers off the UI thread.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_reply_language(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::reply_language::project_json) }
}

/// Project one filed list or join several managers' lists, without a runtime handle.
///
/// # Safety
/// A non-null `input` must be readable for `length` bytes during this call.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_todo_counts(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::todo_counts::project_json) }
}

/// Resolve preferences or report drift without writing back.
///
/// # Safety
/// A non-null `input` must be readable for `length` bytes during this call.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_pref_scope(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::pref_scope::project_json) }
}

/// Test an extension, without reading a file.
///
/// # Safety
/// A non-null `input` must be readable for `length` bytes during this call.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_file_types_ext(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::file_types::project_ext_json) }
}

/// An empty file is text. A null pointer is never an empty file.
///
/// # Safety
/// Within the replay limit, a non-null `head` must be readable for `length` bytes during this call.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_file_types(head: *const u8, length: usize) -> PersonaCoreBytes {
    use persona_core_domain::file_types;
    catch_unwind(AssertUnwindSafe(|| {
        if head.is_null() || length > file_types::MAX_REPLAY_BYTES {
            return None;
        }
        let mime = file_types::project_json(unsafe { slice(head, length) }).ok()?;
        Some(PersonaCoreBytes::from_vec(mime.into_bytes()))
    }))
    .ok()
    .flatten()
    .unwrap_or_else(PersonaCoreBytes::empty)
}

/// Extract compact turn highlights or overlay one cold session's stars.
///
/// # Safety
/// Non-null `input` must be readable and immutable for `length` bytes during the call.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_timeline_highlights(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::timeline_highlights::project_json) }
}

/// A non-waiting row returns owned JSON `null`.
///
/// # Safety
/// Non-null `input` must be readable and immutable for `length` bytes during the call.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_todo_wait(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::todo_wait::project_json) }
}

/// Replay owner setup without reading or modifying persistent settings.
///
/// # Safety
/// Non-null `input` must be readable and immutable for `length` bytes during the call.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_onboarding(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::onboarding::project_json) }
}

/// Borrow raw, straight RGBA8 rather than a JSON pixel array. Check the byte budget before making a slice.
///
/// # Safety
/// For a valid byte length, a non-null `rgba` must be readable and immutable for `length` bytes during this call.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_look_colors(rgba: *const u8, length: usize) -> PersonaCoreBytes {
    use persona_core_domain::look_colors;
    catch_unwind(AssertUnwindSafe(|| {
        if rgba.is_null() || !look_colors::valid_length(length) {
            return None;
        }
        let seed = look_colors::project_json(unsafe { slice(rgba, length) }).ok()?;
        Some(PersonaCoreBytes::from_vec(seed.into_bytes()))
    }))
    .ok()
    .flatten()
    .unwrap_or_else(PersonaCoreBytes::empty)
}

/// Replays sidebar placement or normalizes a saved arrangement, without writing preferences.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_navigation(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::navigation::project_json) }
}

/// Replays usage meter visibility against an explicit instant.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_usage_windows(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::usage_windows::project_json) }
}

/// Names one agent or a batch. JSON null is distinct from failure.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_agent_names(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::agent_names::project_json) }
}

/// Read or write forwarded context blocks without opening their links.
///
/// # Safety
/// Non-null `input` must be readable and immutable for `length` bytes during the call.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_forward(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::forward::project_json) }
}

/// Classify an instant in a caller-provided calendar.
///
/// # Safety
/// Non-null `input` must be readable and immutable for `length` bytes during the call.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_time_rule(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::time_rule::project_json) }
}

/// Bound an encoded argument object, returning the JSON document itself.
///
/// # Safety
/// Non-null `input` must be readable and immutable for `length` bytes during the call.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_input_clip(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::input_clip::project_json) }
}

// Share the rewind replay's pointer and panic boundary; keep every export host/debug only.
macro_rules! export_replay {
    ($entry:ident, $($domain:ident)::+, $limit:expr) => {
        /// # Safety
        /// Non-null `input` must be readable and immutable for `length` bytes during the call.
        #[cfg(not(feature = "release-android"))]
        #[unsafe(no_mangle)]
        pub unsafe extern "C" fn $entry(input: *const u8, length: usize) -> PersonaCoreBytes {
            if input.is_null() || length > $limit {
                return PersonaCoreBytes::empty();
            }
            unsafe { replay_json(input, length, persona_core_domain::$($domain)::+::project_json) }
        }
    };
}

#[cfg(not(feature = "release-android"))]
use persona_core_domain::REPLAY_LIMIT;

export_replay!(persona_core_project_rewind_edit, rewind_edit, isize::MAX as usize);
export_replay!(persona_core_project_session_info, session_info, REPLAY_LIMIT);
export_replay!(
    persona_core_project_provider_import_link,
    provider_import_link,
    REPLAY_LIMIT
);
export_replay!(persona_core_project_inbox_sources, inbox_sources, REPLAY_LIMIT);
#[cfg(feature = "chat-replay")]
export_replay!(persona_core_project_bot_sessions, bot_sessions, REPLAY_LIMIT);
#[cfg(feature = "chat-replay")]
export_replay!(persona_core_project_passed_up_cards, passed_up_cards, REPLAY_LIMIT);
#[cfg(feature = "chat-replay")]
export_replay!(
    persona_core_project_chat_export,
    chat_export,
    persona_core_domain::chat_export::MAX_BYTES
);
export_replay!(persona_core_project_approval_policy, approval_policy, REPLAY_LIMIT);
#[cfg(feature = "frame-replay")]
export_replay!(
    persona_core_project_screen_link,
    screen_link,
    persona_core_domain::screen_link::MAX_BYTES
);
#[cfg(feature = "frame-replay")]
export_replay!(
    persona_core_project_screen_video,
    screen_video,
    persona_core_domain::screen_video::MAX_BYTES
);
#[cfg(feature = "screen-tiers")]
export_replay!(
    persona_core_project_screen_tier_ladder,
    screen_tiers::ladder,
    REPLAY_LIMIT
);
#[cfg(feature = "screen-tiers")]
export_replay!(
    persona_core_project_screen_tier_signals,
    screen_tiers::signals,
    REPLAY_LIMIT
);
#[cfg(feature = "screen-tiers")]
export_replay!(
    persona_core_project_screen_tier_policy,
    screen_tiers::policy,
    REPLAY_LIMIT
);
export_replay!(persona_core_project_todo_writes, todo_writes, REPLAY_LIMIT);
export_replay!(persona_core_project_comments, comments, REPLAY_LIMIT);
export_replay!(persona_core_project_map_tiles, map_tiles, REPLAY_LIMIT);
#[cfg(feature = "meeting-echo")]
export_replay!(persona_core_project_meeting_echo, meeting_echo, REPLAY_LIMIT);
#[cfg(feature = "status-replay")]
export_replay!(
    persona_core_project_meeting_transcription_problems,
    meeting_transcription_problems,
    REPLAY_LIMIT
);
#[cfg(feature = "status-replay")]
export_replay!(persona_core_project_capability_matrix, capability_matrix, REPLAY_LIMIT);
#[cfg(feature = "snapshot-replay")]
export_replay!(persona_core_project_speakers_align, speakers_align, REPLAY_LIMIT);
#[cfg(feature = "snapshot-replay")]
export_replay!(persona_core_project_agent_highlights, agent_highlights, REPLAY_LIMIT);
#[cfg(feature = "snapshot-replay")]
export_replay!(persona_core_project_todo_push, todo_push, REPLAY_LIMIT);
#[cfg(feature = "lookup-background-presets")]
export_replay!(
    persona_core_project_people_lookup_bounds,
    people_lookup_bounds,
    REPLAY_LIMIT
);
#[cfg(feature = "lookup-background-presets")]
export_replay!(
    persona_core_project_main_chat_background,
    main_chat_background,
    REPLAY_LIMIT
);
#[cfg(feature = "lookup-background-presets")]
export_replay!(persona_core_project_onboard_presets, onboard_presets, REPLAY_LIMIT);
#[cfg(feature = "handoff-replay")]
export_replay!(persona_core_project_preview_handoff, preview_handoff, REPLAY_LIMIT);
#[cfg(feature = "handoff-replay")]
export_replay!(persona_core_project_plan_continuation, plan_continuation, REPLAY_LIMIT);
#[cfg(feature = "handoff-replay")]
export_replay!(persona_core_project_persona_cards, persona_cards, REPLAY_LIMIT);
#[cfg(feature = "halfclose-handoff-plan")]
export_replay!(persona_core_project_port_halfclose, port_halfclose, REPLAY_LIMIT);
#[cfg(feature = "halfclose-handoff-plan")]
export_replay!(persona_core_project_handoff_todo_sync, handoff_todo_sync, REPLAY_LIMIT);
#[cfg(feature = "halfclose-handoff-plan")]
export_replay!(persona_core_project_plan_snapshot, plan_snapshot, REPLAY_LIMIT);

/// Compute slot geometry and reading order from a normalized graph.
///
/// # Safety
/// Non-null `input` must be readable and immutable for `length` bytes during the call.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_graph_layout(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::graph_layout::project_json) }
}

/// Replay either the published progress or the wait line, without starting work.
///
/// # Safety
/// Non-null `input` must be readable and immutable for `length` bytes during the call.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_minutes_wait(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::minutes_wait::project_json) }
}

/// Estimate expiry and incremental cost using the caller's instant and prices.
///
/// # Safety
/// Non-null `input` must be readable and immutable for `length` bytes during the call.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_prompt_cache(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::prompt_cache::project_json) }
}

/// Project resolved deadlines, join visible rows or compute one boundary wait.
///
/// # Safety
/// Non-null `input` must be readable and immutable for `length` bytes during the call.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_due_groups(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::due_groups::project_json) }
}

/// Replay content-free attention statistics or an offline policy decision.
///
/// # Safety
/// Non-null `input` must be readable and immutable for `length` bytes during the call.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_attention_decay(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::attention_decay::project_json) }
}

/// Encode or decode a pixel scroll, without sending it.
///
/// # Safety
/// Non-null `input` must be readable and immutable for `length` bytes during the call.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_screen_input(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::screen_input::project_json) }
}

/// Applies one question-answer operation (`persona_core::answer::Input`). Returns the complete `Transition` JSON, or
/// an empty buffer when the operation is not allowed to produce one (invalid page, out-of-range option). Pure
/// function, same buffer ownership as `persona_core_project_sort`.
///
/// # Safety
/// `input` is valid for `length` bytes of UTF-8 JSON.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_answer(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let Some(input) = json_input::<persona_core_domain::answer::Input>(input, length) else {
            return PersonaCoreBytes::empty();
        };
        let Some(transition) = persona_core_domain::answer::project(&input) else {
            return PersonaCoreBytes::empty();
        };
        json_output(&transition)
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Formats a question option's display text and recommendation flag. Unlike the other projections the input is a
/// bare JSON string (the option label), not an object; the output is the `Display` JSON. Pure function, same buffer
/// ownership as `persona_core_project_sort`.
///
/// # Safety
/// `input` is valid for `length` bytes of UTF-8 JSON.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_display_answer(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let Some(label) = json_input::<String>(input, length) else {
            return PersonaCoreBytes::empty();
        };
        json_output(&persona_core_domain::answer::display(&label))
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Splits streamed text into finished blocks and an unfinished tail (`persona_core::stream_chunks::Input`). Returns
/// the complete `{done, tail}` JSON. Pure function, same buffer ownership as `persona_core_project_sort`.
///
/// # Safety
/// `input` is valid for `length` bytes of UTF-8 JSON.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_stream_chunks(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let Some(input) = json_input::<persona_core_domain::stream_chunks::Input>(input, length) else {
            return PersonaCoreBytes::empty();
        };
        json_output(&persona_core_domain::stream_chunks::split(&input))
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Repairs a streaming fence, table or final-block marker (`persona_core::stream_repair::Input`). Returns the
/// complete `{repaired, end}` JSON. Pure function, same buffer ownership as `persona_core_project_sort`.
///
/// # Safety
/// `input` is valid for `length` bytes of UTF-8 JSON.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_stream_repair(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let Some(input) = json_input::<persona_core_domain::stream_repair::Input>(input, length) else {
            return PersonaCoreBytes::empty();
        };
        json_output(&persona_core_domain::stream_repair::project(&input))
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Removes the drawn info string of a still-open picture fence (`persona_core::stream_repair::PlainFenceInput`).
/// Returns the complete `{text}` JSON. Pure function, same buffer ownership as `persona_core_project_stream_repair`.
///
/// # Safety
/// `input` is valid for `length` bytes of UTF-8 JSON.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_plain_open_fence(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let Some(input) = json_input::<persona_core_domain::stream_repair::PlainFenceInput>(input, length) else {
            return PersonaCoreBytes::empty();
        };
        json_output(&persona_core_domain::stream_repair::plain_open_fence(&input))
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Projects static transcript rows into turns (`persona_core::turns::Input`). Returns a JSON array of complete turn
/// objects; the caller applies the checked-in current-iOS overlay to the fixture's expected turns before comparing.
/// Pure function, same buffer ownership as `persona_core_project_sort`.
///
/// # Safety
/// `input` is valid for `length` bytes of UTF-8 JSON.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_turns(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let Some(input) = json_input::<persona_core_domain::turns::Input>(input, length) else {
            return PersonaCoreBytes::empty();
        };
        json_output(&persona_core_domain::turns::project(&input))
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Projects the first represented work segment's viewed-image line (`persona_core::viewed_images::Input`). Returns
/// the complete `{id, image_ids, is_input, type}` JSON, or an empty buffer when no image produces a viewed line.
/// Pure function, same buffer ownership as `persona_core_project_sort`.
///
/// # Safety
/// `input` is valid for `length` bytes of UTF-8 JSON.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_viewed_images(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let Some(input) = json_input::<persona_core_domain::viewed_images::Input>(input, length) else {
            return PersonaCoreBytes::empty();
        };
        let Some(projection) = persona_core_domain::viewed_images::project(&input) else {
            return PersonaCoreBytes::empty();
        };
        json_output(&projection)
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Applies one recent-conversation or recent-setup operation (`persona_core::recents::Input`). The shown operation
/// receives its persistence predicate as an explicit `existing` string list. Returns the complete fixture-shaped JSON,
/// or an empty buffer for malformed input or an unknown operation. No storage, clock or production adapter is involved.
/// Pure function, same buffer ownership as `persona_core_project_sort`.
///
/// # Safety
/// `input` is valid for `length` bytes of UTF-8 JSON.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_recents(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let Some(input) = json_input::<persona_core_domain::recents::Input>(input, length) else {
            return PersonaCoreBytes::empty();
        };
        let Ok(projection) = persona_core_domain::recents::input_fixture(&input) else {
            return PersonaCoreBytes::empty();
        };
        json_output(&projection)
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Projects background-task calls, descriptions and notice status sequences (`persona_core::task_index::Input`).
/// Returns the complete `Index` JSON. Pure function, same buffer ownership as `persona_core_project_sort`.
///
/// # Safety
/// `input` is valid for `length` bytes of UTF-8 JSON.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_task_index(input: *const u8, length: usize) -> PersonaCoreBytes {
    catch_unwind(AssertUnwindSafe(|| {
        let Some(input) = json_input::<persona_core_domain::task_index::Input>(input, length) else {
            return PersonaCoreBytes::empty();
        };
        json_output(&persona_core_domain::task_index::project(&input))
    }))
    .unwrap_or_else(|_| PersonaCoreBytes::empty())
}

/// Projects one bot row, order or chat list. Not exported by Android Release.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(all(feature = "agent-bots", not(feature = "release-android")))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_agent_bots(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::agent_bots::project_json) }
}

/// Projects one Persona Link snapshot. Not exported by Android Release.
///
/// # Safety
/// `input` is valid for `length` bytes, or null with length zero.
#[cfg(not(feature = "release-android"))]
#[unsafe(no_mangle)]
pub unsafe extern "C" fn persona_core_project_attention(input: *const u8, length: usize) -> PersonaCoreBytes {
    unsafe { replay_json(input, length, persona_core_domain::attention::project_json) }
}
