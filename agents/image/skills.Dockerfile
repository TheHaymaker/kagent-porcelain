# The platform agents' skills as an OCI image for AgentTemplate
# spec.skills[].source.oci (P2.26; Brett, 16 Dec 2026). kagent mounts the
# whole image read-only and validates each selected skill (regular files and
# directories only, size limits, no escaping symlinks), so it is built FROM
# scratch with only the package contents. up.sh skills_image builds it in
# Cloud Build (deploy/gcp/skills-cloudbuild.yaml), tagged with the last
# commit that changed agents/skills, and pins the agents to its digest:
#
#   docker build -f agents/image/skills.Dockerfile -t IMAGE agents/skills
FROM scratch
COPY plugin.json /plugin.json
COPY skills/ /skills/
