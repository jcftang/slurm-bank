# Pass --with docs to rpmbuild if you want the HTML documentation (requires ikiwiki)

%global debug_package %{nil}
%global __strip /bin/true

Name:           slurm-bank
Version:        1.5.0
Release:        1%{?dist}
Summary:        SLURM Bank, resource allocation banking for Slurm

Group:          System
License:        GPLv2
URL:            http://www.tchpc.tcd.ie/
Source0:        slurm-bank-%{version}.tar.gz
BuildRoot:      %{_tmppath}/%{name}-%{version}-%{release}-root-%(%{__id_u} -n)

BuildRequires:  clang >= 16, perl, make, which
Requires:       slurm >= 2.2.0

%define path_settings HTMLDIR=%{_docdir}/%{name}-%{version}/html

%description
SLURM Bank implements resource allocation banking for Slurm to replace
Maui and GOLD.

With sbank you can deposit, deduct, transfer, refund, and expire CPU,
GPU, billing, and other TRES hours on Slurm accounts, inspect live and
historical balances, manage projects and users, and record banking
mutations in an append-only audit ledger.

%prep
%setup -q

%build
make %{?_smp_mflags} CFLAGS="$RPM_OPT_FLAGS" \
	%{path_settings} \
	all %{?_with_docs: docs}


%install
rm -rf %{buildroot}
make DESTDIR=%{buildroot} \
	%{path_settings} \
	install %{?_with_docs: install-docs}
(find $RPM_BUILD_ROOT%{_bindir} -type f | sed -e s@^$RPM_BUILD_ROOT@@) > bin-man-doc-files

mkdir -p $RPM_BUILD_ROOT%{_sysconfdir}/bash_completion.d
install -m 644 src/sbank.bash_completion $RPM_BUILD_ROOT%{_sysconfdir}/bash_completion.d/sbank

%clean
rm -rf %{buildroot}


%files -f bin-man-doc-files
%defattr(-,root,root,-)
%doc AUTHORS README
%{_mandir}/*
%{_sysconfdir}/bash_completion.d/sbank
%if %{?_with_docs:1}0
%doc html/*
%else
%doc doc/*
%endif

%changelog
* Wed Dec 09 2026 Jimmy Tang <jcftang@gmail.com> - 1.5.0-1
- Align package version metadata with 1.5.0 release
- Drop perl(Switch) runtime requirement and avoid owning /etc/bash_completion.d
- Add sbank-deduct manual page

* Thu Jun 06 2013 Paddy Doyle <paddy@tchpc.tcd.ie> - 1.3.2
Add a '-s yyyy-mm-dd' start-date parameter to balance report.

* Thu May 30 2013 Paddy Doyle <paddy@tchpc.tcd.ie> - 1.3.1
Change usage reporting from sshare to sreport (change from local to Slurmdbd).

* Wed Jun 08 2011 Jimmy Tang <jtang@tchpc.tcd.ie> - 1.1.1.2-2
Include bash completion when installing

* Wed May 18 2011 Jimmy Tang <jtang@tchpc.tcd.ie> - 1.0-1
Initial creation of spec file

