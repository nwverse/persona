package persona.feature.agents.taskskernel

import persona.core.contracts.api.PersonalTodoItem
import persona.core.contracts.generated.TodoBoardDue
import persona.core.data.ProjectionAdapters
import persona.core.domain.tasks.TodoDueSection

// Keep feature types here. Even the conversion of the displayed sections runs on the data worker.
internal fun observePersonalDue(due: TodoBoardDue, visible: List<PersonalTodoItem>, narrowed: Boolean,
    local: List<PersonalTodoDueSection>, submit: (TodoBoardDue, List<PersonalTodoItem>, Boolean,
        () -> List<TodoDueSection<PersonalTodoItem>>) -> Unit = ProjectionAdapters::personalDue) {
    submit(due, visible, narrowed) { local.map { TodoDueSection(it.key, it.items, it.count) } }
}
