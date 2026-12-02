import { createTheme } from "@mantine/core";
import glassMenu from "./glass-menu.module.css";

const glassDropdown = { classNames: { dropdown: glassMenu.dropdown } };

export const theme = createTheme({
  fontFamily: "var(--app-font-family)",
  headings: { fontFamily: "var(--app-font-family)" },
  primaryColor: "samtdi",
  primaryShade: 8,
  defaultRadius: "sm",
  components: {
    Popover: glassDropdown,
    Menu: glassDropdown,
    Combobox: glassDropdown,
    Select: glassDropdown,
  },
  colors: {
    samtdi: [
      "#eef8f0", "#deeee2", "#bbdcc3", "#96cba4", "#76ba87",
      "#5eab72", "#4c9d60", "#37894d", "#1a7138", "#11572b",
    ],
  },
});
