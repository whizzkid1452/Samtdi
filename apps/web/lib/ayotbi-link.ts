/** The desktop app's "open in Ayotbi" link. The desktop app parses exactly this format. */
export function ayotbiLink({ origin, project, branch, review }: { origin: string; project: string; branch: string; review?: string }) {
  const query = "origin=" + encodeURIComponent(origin) + "&project=" + encodeURIComponent(project) +
    "&branch=" + encodeURIComponent(branch) + (review ? "&review=" + encodeURIComponent(review) : "");
  return "ayotbi://open?" + query;
}
