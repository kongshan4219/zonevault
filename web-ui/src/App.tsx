import { useState } from "react";
import LoginPage from "./LoginPage";
import PlaceholderHome from "./PlaceholderHome";

// No router: this slice explicitly avoids adding a routing dependency and
// switches views with local state instead (docs/slices/01-login.md §3
// decision 8). Reloading the page returns to the login view because there is
// no session-check endpoint yet — expected for now, not a bug.
type View = "login" | "home";

export default function App() {
  const [view, setView] = useState<View>("login");

  return view === "login" ? (
    <LoginPage onLoggedIn={() => setView("home")} />
  ) : (
    <PlaceholderHome onLoggedOut={() => setView("login")} />
  );
}
