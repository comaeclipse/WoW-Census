import { showDashboard } from "./dashboard.mjs";
import { internal } from "./production.mjs";

export default {
  fetch(request, env) {
    if (new URL(request.url).pathname.startsWith("/internal/")) return internal(request, env);
    return showDashboard(request, env);
  },
};
