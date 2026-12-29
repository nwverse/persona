package persona.spacepro.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Switch
import com.pico.spatial.ui.design.Text
import persona.spacepro.R
import persona.spacepro.headset.HeadsetPhoneTool
import persona.spacepro.state.SpatialResidentAssistantCoordinator

/** Settings for the resident headset assistant: the side anchor, and which headset actions Persona may call. */
@Composable
internal fun SpatialResidentAssistantSection(
    resident: SpatialResidentAssistantCoordinator,
    modifier: Modifier = Modifier,
) {
    val state by resident.state.collectAsState()
    Column(modifier = modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
        SwitchRow(
            title = stringResource(R.string.spacepro_resident_anchor_setting),
            subtitle = stringResource(R.string.spacepro_resident_anchor_setting_hint),
            checked = state.anchorEnabled,
            onChange = resident::setAnchorEnabled,
        )
        SwitchRow(
            title = stringResource(R.string.spacepro_resident_tools_setting),
            subtitle = stringResource(R.string.spacepro_resident_tools_setting_hint),
            checked = state.tools.masterEnabled,
            onChange = resident::setToolsMaster,
        )
        if (state.tools.masterEnabled) {
            for (tool in HeadsetPhoneTool.entries.filter { it in resident.supportedTools() }) {
                SwitchRow(
                    title = stringResource(toolLabel(tool)),
                    subtitle = null,
                    checked = tool in state.tools.enabledTools,
                    onChange = { resident.setTool(tool, it) },
                )
            }
        }
    }
}

private fun toolLabel(tool: HeadsetPhoneTool): Int = when (tool) {
    HeadsetPhoneTool.Status -> R.string.spacepro_resident_tool_status
    HeadsetPhoneTool.VolumeSet -> R.string.spacepro_resident_tool_volume
    HeadsetPhoneTool.BrightnessSet -> R.string.spacepro_resident_tool_brightness
    HeadsetPhoneTool.AppOpen -> R.string.spacepro_resident_tool_app
    HeadsetPhoneTool.MediaControl -> R.string.spacepro_resident_tool_media
    HeadsetPhoneTool.TimerStart -> R.string.spacepro_resident_tool_timer
    HeadsetPhoneTool.ScreenshotLatest -> R.string.spacepro_resident_tool_screenshot
    HeadsetPhoneTool.SettingsOpen -> R.string.spacepro_resident_tool_settings
}

@Composable
private fun SwitchRow(title: String, subtitle: String?, checked: Boolean, onChange: (Boolean) -> Unit) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            Text(text = title, style = spatialSubtitleStyle(), color = PicoTheme.colorScheme.labelPrimary)
            if (subtitle != null) {
                Text(text = subtitle, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)
            }
        }
        Switch(checked = checked, onCheckedChange = onChange)
    }
}
