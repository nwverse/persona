package bot

// Local strings the plugin itself shows. Host-generated text (press results) already arrives in the
// owner's language; these cover local rejections before the host is consulted.
var messages = map[string]map[string]string{
	"en": {
		"owner_only":                       "Only the paired owner can use these buttons.",
		"invalid_callback":                 "This button is no longer valid.",
		"press_failed":                     "The action could not be delivered.",
		"press_check_app":                  "The result is taking longer; please check the Persona App for the outcome.",
		"chat_not_allowed":                 "Buttons only work in your private chat or an enabled group.",
		"card_ended":                       "This question has ended.",
		"forward_image":                    "[image]",
		"forward_clipped":                  "... (remaining forwarded messages were clipped)",
		"forward_empty":                    "(empty forwarded message)",
		"forward_bot_sender":               "Bot",
		"forward_user_sender":              "User",
		"unsupported_forward":              "a merged forward that could not be expanded",
		"unsupported_extra_images":         "extra images (at most 4 per message)",
		"unsupported_total_too_large":      "attachments exceeding the 40 MB message total",
		"unsupported_image_too_large":      "an image exceeding the 3 MB limit",
		"unsupported_image_restricted":     "an image restricted by Feishu permissions",
		"unsupported_image_failed":         "an image that could not be downloaded",
		"unsupported_file_too_large":       "file %s exceeding the 50 MB limit",
		"unsupported_file_total_too_large": "file %s exceeding the 40 MB message total",
		"unsupported_file_restricted":      "file %s restricted by Feishu permissions",
		"unsupported_file_failed":          "file %s that could not be downloaded",
		"unsupported_audio":                "a voice or audio message",
		"unsupported_video":                "a video message",
		"unsupported_sticker":              "a sticker",
		"unsupported_type":                 "an unsupported %s message",
	},
	"zh-Hans": {
		"owner_only":                       "只有配对的主人可以使用这些按钮。",
		"invalid_callback":                 "这个按钮已失效。",
		"press_failed":                     "操作未能送达。",
		"press_check_app":                  "处理结果较慢，请在 Persona App 中查看最终结果。",
		"chat_not_allowed":                 "按钮仅可在主人私聊或已启用的群里使用。",
		"card_ended":                       "该问题已结束。",
		"forward_image":                    "[图片]",
		"forward_clipped":                  "……（其余合并转发消息已截断）",
		"forward_empty":                    "（空合并转发消息）",
		"forward_bot_sender":               "机器人",
		"forward_user_sender":              "用户",
		"unsupported_forward":              "一条未能展开的合并转发消息",
		"unsupported_extra_images":         "多余的图片（每条消息最多 4 张）",
		"unsupported_total_too_large":      "附件合计超过 40 MB 上限",
		"unsupported_image_too_large":      "一张超过 3 MB 上限的图片",
		"unsupported_image_restricted":     "一张受飞书权限限制无法下载的图片",
		"unsupported_image_failed":         "一张未能下载的图片",
		"unsupported_file_too_large":       "文件 %s 超过 50 MB 上限",
		"unsupported_file_total_too_large": "文件 %s 超出 40 MB 附件总上限",
		"unsupported_file_restricted":      "文件 %s 受飞书权限限制无法下载",
		"unsupported_file_failed":          "未能下载的文件 %s",
		"unsupported_audio":                "一条语音/音频消息",
		"unsupported_video":                "一条视频消息",
		"unsupported_sticker":              "一个表情贴纸",
		"unsupported_type":                 "一条暂不支持的 %s 消息",
	},
	"ja": {
		"owner_only":                       "このボタンを使えるのはペアリングされた所有者だけです。",
		"invalid_callback":                 "このボタンは無効です。",
		"press_failed":                     "操作を送信できませんでした。",
		"press_check_app":                  "結果の確認に時間がかかっています。Persona App で結果をご確認ください。",
		"chat_not_allowed":                 "ボタンは所有者のチャットまたは有効なグループでのみ使用できます。",
		"card_ended":                       "この質問は終了しました。",
		"forward_image":                    "[画像]",
		"forward_clipped":                  "…（残りの転送メッセージは省略されました）",
		"forward_empty":                    "（空の転送メッセージ）",
		"forward_bot_sender":               "ボット",
		"forward_user_sender":              "ユーザー",
		"unsupported_forward":              "展開できなかったまとめ転送メッセージ",
		"unsupported_extra_images":         "追加の画像（1メッセージあたり最大4枚）",
		"unsupported_total_too_large":      "合計40 MBの上限を超える添付ファイル",
		"unsupported_image_too_large":      "3 MBの上限を超える画像",
		"unsupported_image_restricted":     "Feishuの権限制限によりダウンロードできない画像",
		"unsupported_image_failed":         "ダウンロードできなかった画像",
		"unsupported_file_too_large":       "50 MBの上限を超えるファイル %s",
		"unsupported_file_total_too_large": "合計40 MBの上限を超えるファイル %s",
		"unsupported_file_restricted":      "Feishuの権限制限によりダウンロードできないファイル %s",
		"unsupported_file_failed":          "ダウンロードできなかったファイル %s",
		"unsupported_audio":                "音声・オーディオメッセージ",
		"unsupported_video":                "動画メッセージ",
		"unsupported_sticker":              "スタンプ",
		"unsupported_type":                 "未対応の %s メッセージ",
	},
}

func (s *Service) message(key string) string {
	lang := s.cfg.lang
	if lang == "" {
		lang = "en"
	}
	if table, ok := messages[lang]; ok {
		if text, ok := table[key]; ok && text != "" {
			return text
		}
	}
	return messages["en"][key]
}
