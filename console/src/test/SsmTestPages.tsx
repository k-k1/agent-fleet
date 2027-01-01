// The pages of the AWS profiles and of the SSM hosts side by side, for the tests of what the two share.
// Import it after the test's own vi.mock of the API client.
import { AwsProfiles } from "../features/settings/workspace/AwsProfiles.tsx";
import { SsmHosts } from "../features/settings/workspace/SsmHosts.tsx";

export function SsmTestPages() {
  return (
    <>
      <AwsProfiles />
      <SsmHosts />
    </>
  );
}
