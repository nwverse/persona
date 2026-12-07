import { createContext, useContext } from "react";

/** The assistant selected by the Admin Extensions address. An ordinary Admin visit uses the Hub default. */
export const AdminExtensionAssistant = createContext<string | undefined>(undefined);
export const useAdminExtensionAssistant = () => useContext(AdminExtensionAssistant);
