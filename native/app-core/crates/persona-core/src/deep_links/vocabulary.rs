//! The URL table has no wire schema. Keep each spelling in one place for both directions.

use serde::{Deserialize, Serialize};

macro_rules! page_words {
    ($name:ident { $($variant:ident => $word:literal),+ $(,)? }) => {
        #[derive(Debug, Default, PartialEq, Eq)]
        pub(super) enum $name {
            #[default]
            Root,
            $($variant,)+
            Unknown(String),
        }

        impl $name {
            pub(super) fn parse(raw: &str) -> Self {
                match raw {
                    "" => Self::Root,
                    $($word => Self::$variant,)+
                    other => Self::Unknown(other.to_owned()),
                }
            }

            pub(super) fn as_str(&self) -> &str {
                match self {
                    Self::Root => "",
                    $(Self::$variant => $word,)+
                    Self::Unknown(raw) => raw,
                }
            }

            pub(super) fn is_root(&self) -> bool {
                matches!(self, Self::Root)
            }
        }

        impl Serialize for $name {
            fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
                serializer.serialize_str(self.as_str())
            }
        }

        impl<'de> Deserialize<'de> for $name {
            fn deserialize<D: serde::Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
                String::deserialize(deserializer).map(|raw| Self::parse(&raw))
            }
        }
    };
}

page_words! { KnowledgeKind {
    Projects => "projects", Topics => "topics", Chats => "chats", People => "people",
    Docs => "docs", Meetings => "meetings", Events => "events", Recordings => "recordings",
} }

impl KnowledgeKind {
    pub(super) fn segment(&self) -> Result<&str, &'static str> {
        match self {
            Self::Root | Self::Unknown(_) => Err("deep_links: invalid knowledge kind"),
            _ => Ok(self.as_str()),
        }
    }
}

page_words! { SettingsTab {
    General => "general", Appearance => "appearance", Messaging => "messaging", Persona => "persona",
    Prompts => "prompts", Notifications => "notifications", Models => "models", Agents => "agents",
    Integrations => "integrations", Channels => "channels", Connectors => "connectors", Sources => "sources",
    Extensions => "extensions", Shortcuts => "shortcuts", Advanced => "advanced", Devices => "devices",
    Hub => "hub", Managers => "managers", Knowledge => "knowledge", Avatar => "avatar", Labs => "labs",
    Plugins => "plugins", Sent => "sent",
} }

impl SettingsTab {
    pub(super) fn is_integration(&self) -> bool {
        matches!(
            self,
            Self::Integrations | Self::Channels | Self::Connectors | Self::Sources | Self::Extensions
        )
    }

    // The Go writer emits just four item keys. It passes through a future tab, never its item.
    pub(super) fn write_key(&self) -> Option<&'static str> {
        match self {
            Self::Models => Some("purpose"),
            Self::Channels => Some("channel"),
            Self::Connectors => Some("connector"),
            Self::Extensions => Some("extension"),
            _ => None,
        }
    }

    pub(super) fn read_key(&self) -> Option<&'static str> {
        match self {
            Self::Sources => Some("state"),
            Self::Integrations => Some("integration"),
            _ => self.write_key(),
        }
    }
}
