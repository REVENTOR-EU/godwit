import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import "@/shared/styles.css";
import { loadLocale } from "@/shared/i18n";
import { CalendarPage } from "./CalendarPage";

void loadLocale().then(() =>
  // biome-ignore lint/style/noNonNullAssertion: calendar.html always has #root
  createRoot(document.getElementById("root")!).render(
    <StrictMode>
      <CalendarPage />
    </StrictMode>,
  ),
);
