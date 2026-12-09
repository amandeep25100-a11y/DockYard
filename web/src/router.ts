import { useEffect, useState } from "react";

export interface Route {
  name: string;
  param?: string;
}

function parse(hash: string): Route {
  const path = hash.replace(/^#\/?/, "").split("?")[0];
  const parts = path.split("/").filter(Boolean);
  if (parts.length === 0) return { name: "overview" };
  if (parts[0] === "projects" && parts[1]) return { name: "project", param: parts[1] };
  if (parts[0] === "services" && parts[1]) return { name: "service", param: parts[1] };
  return { name: parts[0] };
}

export function useRoute(): Route {
  const [route, setRoute] = useState<Route>(() => parse(window.location.hash));
  useEffect(() => {
    const onChange = () => setRoute(parse(window.location.hash));
    window.addEventListener("hashchange", onChange);
    return () => window.removeEventListener("hashchange", onChange);
  }, []);
  return route;
}

export function navigate(path: string) {
  if (window.location.hash === `#/${path}`) return;
  window.location.hash = `#/${path}`;
}
