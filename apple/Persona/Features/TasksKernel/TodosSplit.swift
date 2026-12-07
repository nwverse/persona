#if os(iOS)
import Observation

/// On supported hubs the Task Kernel is on by default (#25201). When the hub announces its contracts, Tasks replaces
/// To-dos in navigation and Personal To-dos joins once its module loads, using the same page keys as the web.
/// Item links and the calendar can still open Personal To-dos setup (`PersonalTodosStartingView`) while it is unavailable.
enum TodosSplit {
    /// Whether To-dos has split, from the hub's features.
    nonisolated static func isOn(features: Set<String>) -> Bool {
        features.contains("tasks_contracts_v1")
    }

    nonisolated static func hasPersonalTodos(features: Set<String>) -> Bool {
        features.contains("module.personal-todos")
    }

    /// Opens to-do `id` on its own side of the To-dos place when To-dos has split, for a link to it; false otherwise,
    /// for the caller to open its detail as it always has.
    @MainActor static func openTodo(_ id: String, model: AppModel = .shared) -> Bool {
        guard isOn(features: model.hubFeatures) else { return false }
        TodosSurfaceRequest.shared.open(todo: id) { model.showShellPage(.todos) }
        return true
    }
}

/// Which side of the To-dos place its sidebar entry asked for, once To-dos has split: Tasks or Personal To-dos; and a
/// to-do a link, the widget or Overview opened there, pushed once the place can (`TasksKernelPlaceView`).
@MainActor @Observable final class TodosSurfaceRequest {
    static let shared = TodosSurfaceRequest()
    var surface: TasksKernelSurface = .core
    /// A to-do to open on `surface`'s side, taken by the place when it pushes it.
    var detail: String?

    /// The entry for `surface` was tapped: the place, open or opening, shows that side.
    func open(_ surface: TasksKernelSurface, then run: () -> Void) {
        self.surface = surface
        run()
    }

    /// One to-do, on the side it belongs to: a task on Tasks, any other on Personal To-dos (`side(of:)`).
    func open(todo id: String, then run: () -> Void) {
        surface = Self.side(of: TodoStore.shared.todo(id: id))
        detail = id
        run()
    }

    /// Personal To-dos' calendar: the Overview's calendar card, the To-dos widgets.
    func openCalendar(then run: () -> Void) {
        surface = .personal
        StoredValue(wrappedValue: TodosViewMode.list, "todos.view").wrappedValue = .calendar
        run()
    }

    /// The side a to-do belongs to: an Agent's task on Tasks, a personal one on Personal To-dos; one this app has not
    /// read on Tasks, as the web opens it (`web/src/lib/todos-split.ts`).
    nonisolated static func side(of todo: TodoItem?) -> TasksKernelSurface {
        guard let todo else { return .core }
        return todo.isAgentTask ? .core : .personal
    }
}
#endif
