import { reactive } from 'vue'

// Shared daemon connection state, written by api.ts and read by the banner in App.vue.
export const connection = reactive({
  /** The daemon answered HTTP 401: the browser has no valid session cookie. */
  unauthorised: false,
  /** The last HTTP request failed at the network level (daemon not reachable). */
  apiDown: false,
  /** The SSE event stream is disconnected. */
  streamDown: false,
  /** Most recent connection error text, for the banner detail. */
  lastError: '',
})
