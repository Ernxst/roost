import { onPreferences, preferences, type ThemePreferences } from "mygo-runtime";
import { render } from "preact";
import { App } from "./app";
import "./style.css";

// Reduce Transparency turns the rail's material into plain paper.
const applyPreferences = ({ reduceTransparency }: ThemePreferences) =>
  document.documentElement.classList.toggle("opaque", reduceTransparency);
applyPreferences(preferences());
onPreferences(applyPreferences);

render(<App />, document.getElementById("app")!);
