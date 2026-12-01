import { execFileSync } from 'node:child_process';
import { readFileSync, writeFileSync } from 'node:fs';

const stableVersion = /^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/;
const git = (...args) => execFileSync('git', args, { encoding: 'utf8' }).trim();
const tags = () => git('tag', '--list', 'v*', '--sort=-version:refname')
  .split('\n')
  .filter(tag => stableVersion.test(tag.slice(1)));

function validateVersion(version) {
  if (!stableVersion.test(version ?? '') || version.trim() !== version) {
    throw new Error('Enter a stable SemVer version such as 0.4.0.');
  }

  const major = version.split('.')[0];
  const modulePath = readFileSync('go.mod', 'utf8').match(/^module\s+(\S+)/m)?.[1];
  const moduleMajor = modulePath?.match(/\/v([2-9]|[1-9]\d+)$/)?.[1];
  if (!modulePath || (BigInt(major) >= 2n ? moduleMajor !== major : moduleMajor !== undefined)) {
    throw new Error(`Version ${version} is incompatible with the Go module path ${modulePath}.`);
  }
}

function isNewer(version, baseline) {
  const current = version.split('.').map(BigInt);
  const previous = baseline.slice(1).split('.').map(BigInt);
  const index = current.findIndex((value, i) => value !== previous[i]);
  return index >= 0 && current[index] > previous[index];
}

function checkTag(version, mode) {
  validateVersion(version);
  const tag = `v${version}`;
  const latest = tags()[0];
  if (mode === 'publish' && tags().includes(tag)) {
    if (git('rev-parse', `refs/tags/${tag}^{commit}`) !== git('rev-parse', 'HEAD')) {
      throw new Error(`Tag ${tag} points to another commit.`);
    }
    return;
  }
  if (latest && !isNewer(version, latest)) {
    throw new Error(`Version ${version} must be newer than ${latest}.`);
  }
  if (latest) {
    git('merge-base', '--is-ancestor', `refs/tags/${latest}`, 'HEAD');
  }
}

function updateReadme(readme, tag) {
  const examples = [
    /^git -C proto checkout v\d+\.\d+\.\d+$/gm,
    /^require github\.com\/MaxShotLab\/maxshot-proto v\d+\.\d+\.\d+$/gm,
    /^go get github\.com\/MaxShotLab\/maxshot-proto@v\d+\.\d+\.\d+$/gm,
    /"github:MaxShotLab\/maxshot-proto#v\d+\.\d+\.\d+"/g,
  ];
  for (const example of examples) {
    if ([...readme.matchAll(example)].length !== 1) {
      throw new Error(`Expected exactly one README example matching ${example}.`);
    }
    readme = readme.replace(example, match => match.replace(/v\d+\.\d+\.\d+/, tag));
  }
  return readme;
}

function changelogSection(changelog, tag) {
  const sections = changelog.split(/(?=^## )/m);
  const section = sections.find(part => part.startsWith(`## ${tag}\n`));
  return section?.slice(`## ${tag}\n`.length).trim();
}

function prepare(version, notesPath) {
  checkTag(version, 'prepare');
  const tag = `v${version}`;
  const manifest = JSON.parse(readFileSync('package.json', 'utf8'));
  const readme = updateReadme(readFileSync('README.md', 'utf8'), tag);
  const notes = readFileSync(notesPath, 'utf8').trim().replace(/^## /gm, '### ');
  const changelog = readFileSync('CHANGELOG.md', 'utf8');
  const firstSection = changelog.indexOf('\n## ');
  const intro = firstSection < 0 ? changelog : changelog.slice(0, firstSection);
  const history = firstSection < 0 ? [] : changelog.slice(firstSection + 1).split(/(?=^## )/m);
  const kept = history.filter(section => !section.startsWith(`## ${tag}\n`));

  manifest.version = version;
  writeFileSync('package.json', `${JSON.stringify(manifest, null, 2)}\n`);
  writeFileSync('README.md', readme);
  writeFileSync('CHANGELOG.md', [intro.trimEnd(), `## ${tag}\n\n${notes}`, ...kept.map(section => section.trimEnd())].join('\n\n') + '\n');
}

function releaseNotes(version) {
  checkTag(version, 'publish');
  const tag = `v${version}`;
  const manifest = JSON.parse(readFileSync('package.json', 'utf8'));
  const readme = readFileSync('README.md', 'utf8');
  const changelog = readFileSync('CHANGELOG.md', 'utf8');
  const notes = changelogSection(changelog, tag);
  if (manifest.version !== version || updateReadme(readme, tag) !== readme || !notes) {
    throw new Error(`Release metadata does not match ${tag}.`);
  }
  return notes;
}

try {
  const [command, version, notesPath] = process.argv.slice(2);
  switch (command) {
    case 'tags':
      console.log(tags().join('\n'));
      break;
    case 'check':
      checkTag(version, 'prepare');
      break;
    case 'prepare':
      prepare(version, notesPath);
      break;
    case 'notes':
      console.log(releaseNotes(version));
      break;
    default:
      throw new Error(`Unknown release command: ${command}`);
  }
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
}
