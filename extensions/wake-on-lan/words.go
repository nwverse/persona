package main

import (
	"errors"
	"fmt"
	"strings"
)

// words are the texts for people, in the caller's language. None may say that a computer woke: Wake-on-LAN gives no
// answer, so all that is known is that the packet was sent.
type words struct {
	sent, unknown, waiting, declined, expired, notAsked      string
	settled, oldSettings                                     string
	askTitle, askBackground, askWaiting                      string
	askSend, askSendLeads, askSkip, askSkipLeads             string
	noSender, allOffline, noNetwork, sendFailed, unconfirmed string
	notRegistered, unsupported, reused                       string
	rowsSkipped, badSettings, row                            string
	rowName, rowMAC, rowAddress, rowTwice                    string
}

func (t *words) badRow(n int, err error) string {
	why := t.badSettings
	switch {
	case errors.Is(err, errName):
		why = t.rowName
	case errors.Is(err, errMAC):
		why = t.rowMAC
	case errors.Is(err, errAddress):
		why = t.rowAddress
	case errors.Is(err, errTwice):
		why = t.rowTwice
	}
	return fmt.Sprintf(t.row, n, why)
}

func wordsFor(locale string) *words {
	switch l := strings.ToLower(locale); {
	case l == "" || strings.HasPrefix(l, "zh"): // the hub's empty locale is zh-Hans
		return &zh
	case strings.HasPrefix(l, "ja"):
		return &ja
	}
	return &en
}

var en = words{
	sent:          "Wake-up packet sent. Persona can't tell whether the computer woke. It shows as online once it connects.",
	unknown:       "Persona can't see whether this computer is awake. Start asks you to approve a wake-up packet.",
	waiting:       "Waiting for you: approve this wake in Needs you. The packet is sent once you do.",
	declined:      "No packet was sent: you didn't approve the last wake.",
	expired:       "No packet was sent: the last wake wasn't approved within 10 minutes. Start it again.",
	notAsked:      "Persona couldn't ask you to approve this wake, so nothing was sent. Try again.",
	settled:       "This request is already over. Start the computer again to send a packet.",
	oldSettings:   "No packet was sent: the computers picked to send it don't have your latest settings yet. Try again in a moment.",
	askTitle:      "Send a wake-up packet to %s?",
	askBackground: "Someone or the assistant asked Persona to start %s (%s). The packet can't be taken back, and nothing tells whether the computer wakes. This request is good for 10 minutes.",
	askWaiting:    "The computer stays as it is. After 10 minutes the request is withdrawn.",
	askSend:       "Send packet",
	askSendLeads:  "A computer you picked sends the packet on its own network.",
	askSkip:       "Don't send",
	askSkipLeads:  "Nothing is sent.",
	noSender:      "No computer is picked to send the packet. Pick one in the Wake on LAN settings.",
	allOffline:    "No packet was sent: the computers picked to send it are offline.",
	noNetwork:     "No packet was sent: no picked computer that is online is on this computer's network.",
	sendFailed:    "The packet couldn't be sent. On a Mac, check that Persona is allowed under Privacy & Security › Local Network.",
	unconfirmed:   "Persona couldn't confirm that the packet was sent. Check that the Wake on LAN program runs on the computers you picked.",
	notRegistered: "This computer isn't registered in the Wake on LAN settings.",
	unsupported:   "Wake on LAN can only send a wake-up packet.",
	reused:        "This request was already used for another computer.",
	rowsSkipped:   "Some registered computers have a wrong MAC address or IPv4 address and are left out. Check the Wake on LAN settings.",
	badSettings:   "These settings can't be read.",
	row:           "Computer %d: %s",
	rowName:       "enter a name.",
	rowMAC:        "enter the MAC address of its network adapter, such as 02:00:5e:10:00:01.",
	rowAddress:    "enter its private IPv4 address on your network, such as 192.168.1.20.",
	rowTwice:      "this MAC address is already registered.",
}

var zh = words{
	sent:          "唤醒包已发送。Persona 无法得知电脑是否醒来，它连上后会显示在线。",
	unknown:       "Persona 看不到这台电脑是否醒着。「启动」会先请你批准，再发送唤醒包。",
	waiting:       "等你批准：请在「需要你」里批准这次唤醒，批准后才会发送唤醒包。",
	declined:      "唤醒包没有发送：上一次唤醒没有得到你的批准。",
	expired:       "唤醒包没有发送：上一次唤醒在 10 分钟内没有得到批准，请重新启动。",
	notAsked:      "Persona 没能向你请求批准，所以什么都没有发送。请重试。",
	settled:       "这个请求已经结束。要发送唤醒包，请重新启动这台电脑。",
	oldSettings:   "唤醒包没有发送：选来发送的电脑还没有收到最新设置，请稍后再试。",
	askTitle:      "向 %s 发送唤醒包？",
	askBackground: "有人或助手要求 Persona 启动 %s（%s）。唤醒包发出后无法撤回，也无法得知电脑是否醒来。这个请求 10 分钟内有效。",
	askWaiting:    "电脑保持现状，10 分钟后请求会撤回。",
	askSend:       "发送唤醒包",
	askSendLeads:  "由你选定的电脑在它所在的网段发送唤醒包。",
	askSkip:       "不发送",
	askSkipLeads:  "什么都不会发送。",
	noSender:      "还没有选择用哪台电脑发送唤醒包，请在 Wake on LAN 设置里选一台。",
	allOffline:    "唤醒包没有发送：选来发送的电脑都不在线。",
	noNetwork:     "唤醒包没有发送：选来发送且在线的电脑，都不在这台电脑的网段里。",
	sendFailed:    "唤醒包发送失败。如果用 Mac 发送，请检查「隐私与安全性 › 本地网络」里是否允许 Persona。",
	unconfirmed:   "无法确认唤醒包是否已发送。请检查所选电脑上的 Wake on LAN 程序是否在运行。",
	notRegistered: "这台电脑没有在 Wake on LAN 设置里登记。",
	unsupported:   "Wake on LAN 只能发送唤醒包。",
	reused:        "这个请求已经用于另一台电脑。",
	rowsSkipped:   "有些登记的电脑 MAC 地址或 IPv4 地址不对，没有列出。请检查 Wake on LAN 设置。",
	badSettings:   "无法读取这些设置。",
	row:           "第 %d 台电脑：%s",
	rowName:       "请填写名称。",
	rowMAC:        "请填写它网卡的 MAC 地址，例如 02:00:5e:10:00:01。",
	rowAddress:    "请填写它在你网络里的私有 IPv4 地址，例如 192.168.1.20。",
	rowTwice:      "这个 MAC 地址已经登记过。",
}

var ja = words{
	sent:          "起動パケットを送信しました。コンピューターが起動したかどうかは Persona では分かりません。接続するとオンラインと表示されます。",
	unknown:       "このコンピューターが起きているかどうかは Persona では分かりません。「起動」を押すと、承認のあとに起動パケットを送信します。",
	waiting:       "承認待ちです。「要対応」でこの起動を承認すると、起動パケットを送信します。",
	declined:      "パケットは送信されていません。前回の起動は承認されませんでした。",
	expired:       "パケットは送信されていません。前回の起動は 10 分以内に承認されませんでした。もう一度起動してください。",
	notAsked:      "承認を求めることができなかったため、何も送信していません。もう一度お試しください。",
	settled:       "このリクエストは終了しています。パケットを送信するには、もう一度起動してください。",
	oldSettings:   "パケットは送信されていません。送信用に選んだコンピューターに最新の設定がまだ届いていません。少し待ってからお試しください。",
	askTitle:      "%s に起動パケットを送信しますか？",
	askBackground: "だれか、またはアシスタントが %s（%s）の起動を求めました。送信したパケットは取り消せず、起動したかどうかも分かりません。このリクエストは 10 分間有効です。",
	askWaiting:    "コンピューターは今の状態のままです。10 分後にリクエストは取り下げられます。",
	askSend:       "パケットを送信",
	askSendLeads:  "選んだコンピューターが自分のネットワークで起動パケットを送信します。",
	askSkip:       "送信しない",
	askSkipLeads:  "何も送信されません。",
	noSender:      "パケットを送信するコンピューターが選ばれていません。Wake on LAN の設定で選んでください。",
	allOffline:    "パケットは送信されていません。送信用に選んだコンピューターがすべてオフラインです。",
	noNetwork:     "パケットは送信されていません。送信用に選んだオンラインのコンピューターは、どれもこのコンピューターと同じネットワークにありません。",
	sendFailed:    "パケットを送信できませんでした。Mac から送信する場合は「プライバシーとセキュリティ › ローカルネットワーク」で Persona が許可されているか確認してください。",
	unconfirmed:   "パケットが送信されたか確認できませんでした。選んだコンピューターで Wake on LAN プログラムが動いているか確認してください。",
	notRegistered: "このコンピューターは Wake on LAN の設定に登録されていません。",
	unsupported:   "Wake on LAN でできるのは起動パケットの送信だけです。",
	reused:        "このリクエストは別のコンピューターに使用済みです。",
	rowsSkipped:   "MAC アドレスまたは IPv4 アドレスが正しくないコンピューターは表示されていません。Wake on LAN の設定を確認してください。",
	badSettings:   "この設定を読み取れません。",
	row:           "%d 台目のコンピューター：%s",
	rowName:       "名前を入力してください。",
	rowMAC:        "ネットワークアダプターの MAC アドレスを入力してください（例：02:00:5e:10:00:01）。",
	rowAddress:    "ネットワーク内のプライベート IPv4 アドレスを入力してください（例：192.168.1.20）。",
	rowTwice:      "この MAC アドレスは登録済みです。",
}
