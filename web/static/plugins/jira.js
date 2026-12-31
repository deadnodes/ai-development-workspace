export const jiraIssues = {
 title: 'Read from Jira',
 cell(issue,{esc,date}) {
  // An agent can hand over its value; it is not from Jira until a read succeeds.
  const source=value=>value!=='jira'?'agent':issue.read_at&&!issue.read_error?'Jira':'Jira, not confirmed';
  const sources=[issue.title&&`Title: ${source(issue.title_source)}`,issue.status&&`Status: ${source(issue.status_source)}`].filter(Boolean);
  const kept=issue.title&&issue.status&&issue.title_source!=='jira'&&issue.status_source!=='jira';
  const read=issue.read_at?`Read ${date(issue.read_at)}`:kept?'Kept by the agent':'Not read yet';
  return `${sources.length?`<small>${esc(sources.join(' · '))}</small>`:''}<small>${esc(read)}</small>${issue.read_error?`<small><span class="error">${esc(issue.read_error)}</span></small>`:''}`;
 }
};
