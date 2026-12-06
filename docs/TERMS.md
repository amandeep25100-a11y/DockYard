# Terms of service (template — requires legal review)

> **Status: draft, not legal advice.** This file is a starting point for an
> operator who offers a Dockyard instance to other people. Do not present it as a
> final agreement without review by a qualified lawyer in the relevant
> jurisdiction.

## 1. The software

Dockyard is self-hosted software provided under the Apache-2.0 licence, without
warranty. The operator of an instance — not the Dockyard project — provides the
service, controls the data and is responsible for it.

## 2. Acceptable use

You may not use the instance to:

- deploy or distribute malware, or attack other systems;
- process data you are not authorised to process;
- attempt to escape containers, access other tenants' data, or disrupt the host;
- send spam or violate applicable law.

## 3. Accounts

You are responsible for keeping your credentials confidential and for activity
under your account. There is no self-service password reset by email; the operator
can reset credentials with database access.

## 4. Service limits

The operator may set CPU, memory, build-time, retention and rate limits. There is
no uptime guarantee, SLA or backup guarantee unless the operator states one in
writing. The software has no high-availability control plane.

## 5. Security responsibilities

You must only connect repositories you trust: builds execute repository code. The
operator must run the instance behind TLS, keep the host and Docker Engine patched,
and protect the encryption key file.

## 6. Suspension and termination

The operator may suspend or remove projects that violate these terms or endanger
the host. You may delete your account at any time in Settings; deletion removes the
account, sessions and owned projects as described in the privacy notice.

## 7. Liability

To the maximum extent permitted by law, the operator and the Dockyard contributors
are not liable for indirect or consequential loss, data loss, or lost profits. The
software is provided “as is”, without warranties of merchantability or fitness for
a particular purpose.

## 8. Changes

Material changes require notice to users of the instance. Continued use after
notice constitutes acceptance.
