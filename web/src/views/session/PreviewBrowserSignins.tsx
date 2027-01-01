// Direct entry from the remote URL preview to the target computer's Browser sign-ins settings, preselected to the
// remote browser profile that page uses. Like RemotePrivateConfirm, this is a small unmanaged leaf with one atomic
// settings navigation action, so the governed preview panel does not gain a new toolbar entry.
import { IconButton } from "../../ui/atoms";
import { browserSigninsPath, type RemoteBrowserCookieProfile } from "../../lib/cookies";
import { navigate } from "../../lib/router";
import { t } from "../../i18n";

export function PreviewBrowserSignins({ mid, profile, onClose }: {
  mid: string;
  profile: RemoteBrowserCookieProfile;
  onClose: () => void;
}) {
  const openSettings = () => {
    onClose();
    navigate(browserSigninsPath(mid, profile));
  };
  return <IconButton icon="lock" label={t("preview.browser_signins")} onClick={openSettings} testId="preview-browser-signins" />;
}
